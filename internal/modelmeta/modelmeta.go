// Package modelmeta reads and caches the model metadata of Ollama upstreams. It
// is shared by the model lists (what clients are told about a model) and the
// request path (what may be sent to it), so that both agree.
package modelmeta

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"slices"
	"strconv"
	"sync"
	"time"

	"llmgw/internal/clock"
	"llmgw/internal/store"
	"llmgw/internal/upstream"
)

const (
	CallTimeout = 5 * time.Second  // one upstream metadata call
	FailTTL     = 30 * time.Second // retry interval after an upstream failure
	showTTL     = 5 * time.Minute  // Ollama /api/show (rarely changes)
)

// Show is the part of Ollama's /api/show response llmgw uses.
type Show struct {
	Parameters   string         `json:"parameters"`
	ModelInfo    map[string]any `json:"model_info"`
	Capabilities []string       `json:"capabilities"`
	// Parser is Ollama's built-in output parser for the model ("" = none).
	Parser  string `json:"parser"`
	Details struct {
		Family string `json:"family"`
	} `json:"details"`
	// ServingContextLength is the context length Ollama is configured to run the
	// model with (recent versions; 0 = unknown).
	ServingContextLength int `json:"serving_context_length"`
	// ThinkingControls is sent by recent Ollama versions, and only for models
	// whose controls Ollama knows. Values holds booleans and level names.
	ThinkingControls *struct {
		Values  []any `json:"values"`
		Default any   `json:"default"`
	} `json:"thinking"`
}

// Has reports whether the model has a capability.
func (s *Show) Has(capability string) bool { return slices.Contains(s.Capabilities, capability) }

// Architecture returns the model architecture ("" when unknown).
func (s *Show) Architecture() string {
	if a, _ := s.ModelInfo["general.architecture"].(string); a != "" {
		return a
	}
	return s.Details.Family
}

// Thinking returns the model's thinking controls, or nil when unknown.
func (s *Show) Thinking() *upstream.ThinkSupport {
	if s == nil {
		return nil
	}
	if c := s.ThinkingControls; c != nil && len(c.Values) > 0 {
		t := &upstream.ThinkSupport{}
		for _, v := range c.Values {
			switch v := v.(type) {
			case bool:
				if v {
					t.Supported = true
				} else {
					t.Off = true
				}
			case string:
				if v != "" {
					t.Supported = true
					t.Levels = append(t.Levels, v)
				}
			}
		}
		if !t.Supported {
			return &upstream.ThinkSupport{}
		}
		switch d := c.Default.(type) {
		case string:
			t.Default = d
		case bool:
			if !d && t.Off {
				t.Default = "none"
			} else if d && len(t.Levels) == 0 {
				t.Default = "high"
			}
		}
		return t
	}
	if len(s.Capabilities) == 0 {
		return nil
	}
	if !s.Has("thinking") {
		return &upstream.ThinkSupport{}
	}
	// Thinking, but the accepted values are not listed.
	switch s.Architecture() {
	case "gptoss", "gpt-oss":
		return &upstream.ThinkSupport{Supported: true, Levels: []string{"low", "medium", "high"}}
	}
	return &upstream.ThinkSupport{Supported: true, Off: true, Guessed: true}
}

// Model returns what building a request needs to know, or nil when unknown.
func (s *Show) Model() *upstream.OllamaModel {
	if s == nil {
		return nil
	}
	return &upstream.OllamaModel{Think: s.Thinking(), ToolLogprobs: s.Parser != ""}
}

// Shows caches /api/show responses.
type Shows struct {
	Client *http.Client
	Clock  clock.Clock
	Log    *slog.Logger

	cache Cache
}

// Get returns a model's metadata, or nil when it is not available.
func (s *Shows) Get(ctx context.Context, p *store.Provider, model string) *Show {
	v, _ := s.cache.Get("show\x00"+strconv.FormatInt(p.ID, 10)+"\x00"+model, s.Clock.Now(), showTTL, func() (any, bool) {
		// The result is shared, so one caller going away must not fail it.
		cctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), CallTimeout)
		defer cancel()
		q, _ := json.Marshal(map[string]any{"model": model})
		b, err := upstream.Call(cctx, s.Client, p, http.MethodPost, "/api/show", q)
		if err != nil {
			s.Log.Warn("upstream /api/show failed", "provider", p.Name, "model", model, "err", err)
			return nil, false
		}
		var show Show
		if err := json.Unmarshal(b, &show); err != nil {
			return nil, false
		}
		return &show, true
	})
	show, _ := v.(*Show)
	return show
}

// Cache memoizes upstream metadata. Concurrent callers of a missing key wait
// for a single fetch.
type Cache struct {
	mu sync.Mutex
	m  map[string]*cacheEntry
}

type cacheEntry struct {
	done    chan struct{}
	expires time.Time
	val     any
}

// Get returns the cached value for key, fetching it when missing or expired.
// Successful results live for ttl, failures for FailTTL (with a nil value).
func (c *Cache) Get(key string, now time.Time, ttl time.Duration, fetch func() (any, bool)) (any, bool) {
	c.mu.Lock()
	if c.m == nil {
		c.m = map[string]*cacheEntry{}
	}
	if e, ok := c.m[key]; ok {
		select {
		case <-e.done:
			if now.Before(e.expires) {
				c.mu.Unlock()
				return e.val, e.val != nil
			}
		default:
			c.mu.Unlock()
			<-e.done
			return e.val, e.val != nil
		}
	}
	e := &cacheEntry{done: make(chan struct{})}
	c.m[key] = e
	c.mu.Unlock()

	val, ok := fetch()
	if ok {
		e.val, e.expires = val, now.Add(ttl)
	} else {
		e.expires = now.Add(FailTTL)
	}
	close(e.done)
	return e.val, ok
}
