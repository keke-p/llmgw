// Package store provides typed access to providers, aliases and settings.
//
// Alias resolution reads the DB on every request (SQLite is local and the
// queries are indexed), so changes to an alias take effect immediately without
// any cache invalidation.
package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	prm "llmgw/internal/params"
	"llmgw/internal/secret"
)

// ErrNotFound is returned when a row does not exist.
var ErrNotFound = errors.New("not found")

// Provider types.
const (
	ProviderOllama           = "ollama"
	ProviderOpenAICompatible = "openai_compatible"
)

// Provider is an upstream LLM server.
type Provider struct {
	ID                int64
	Name              string
	Type              string
	BaseURL           string
	APIKey            string // decrypted; empty if none
	SupportsAnthropic bool
	// Request adjustments for OpenAI-compatible upstreams.
	UseMaxTokens         bool // send max_completion_tokens as max_tokens
	FillReasoningContent bool // add "" where an assistant message has no reasoning_content
	PromptProgress       bool // llama.cpp: request and use prompt processing progress

	ConnectTimeout *time.Duration
	QueueTimeout   *time.Duration
	TTFTTimeout    *time.Duration
	IdleTimeout    *time.Duration
	MaxDuration    *time.Duration
	MaxConcurrency int
	Enabled        bool

	// Health / discovery state (written by connectivity checks).
	HealthStatus    string // ok | error | "" (unknown)
	HealthError     string
	HealthCheckedAt *time.Time
	ModelsJSON      string // last fetched upstream model list (JSON array of names)
	CreatedAt       time.Time
	UpdatedAt       time.Time
}

// Alias maps a public model name to upstream targets.
type Alias struct {
	ID                    int64
	Name                  string
	Enabled               bool
	Description           string
	TTFTTimeout           *time.Duration
	IdleTimeout           *time.Duration
	MaxDuration           *time.Duration
	FallbackOnTTFTTimeout *bool
	// FallbackOnQueue: when a target's provider is at its concurrency limit,
	// try the next target at once instead of queueing (nil = off).
	FallbackOnQueue *bool
	Params          json.RawMessage
	ModelInfo       ModelInfo // manual metadata overrides for the client model lists
	CreatedAt       time.Time
	// Targets are ordered by priority. Only targets whose provider is enabled
	// are included by ResolveAlias.
	Targets []Target
}

// ModelInfo overrides the model metadata that llmgw reports in the model
// lists for clients (LM Studio compatible /api/v1/models, LiteLLM compatible
// /v1/model/info). A nil field means "detect from the upstream".
type ModelInfo struct {
	ContextLength *int  `json:"context_length,omitempty"`
	Tools         *bool `json:"tools,omitempty"`
	Vision        *bool `json:"vision,omitempty"`
	// PDF is PDF file input. No upstream reports it.
	PDF *bool `json:"pdf,omitempty"`

	// The fields below are reported only by /v1/model/info.
	Reasoning              *bool    `json:"reasoning,omitempty"`
	ReasoningEfforts       []string `json:"reasoning_efforts,omitempty"`
	DefaultReasoningEffort string   `json:"default_reasoning_effort,omitempty"`
	MaxOutputTokens        *int     `json:"max_output_tokens,omitempty"`
	// BaseModel is the model's name in public catalogs, for upstreams that use
	// a different one.
	BaseModel string `json:"base_model,omitempty"`
}

// merge returns m with every field outer sets taking precedence.
func (m ModelInfo) merge(outer ModelInfo) ModelInfo {
	if outer.ContextLength != nil {
		m.ContextLength = outer.ContextLength
	}
	if outer.Tools != nil {
		m.Tools = outer.Tools
	}
	if outer.Vision != nil {
		m.Vision = outer.Vision
	}
	if outer.PDF != nil {
		m.PDF = outer.PDF
	}
	if outer.Reasoning != nil {
		m.Reasoning = outer.Reasoning
	}
	if len(outer.ReasoningEfforts) > 0 {
		m.ReasoningEfforts = outer.ReasoningEfforts
	}
	if outer.DefaultReasoningEffort != "" {
		m.DefaultReasoningEffort = outer.DefaultReasoningEffort
	}
	if outer.MaxOutputTokens != nil {
		m.MaxOutputTokens = outer.MaxOutputTokens
	}
	if outer.BaseModel != "" {
		m.BaseModel = outer.BaseModel
	}
	return m
}

func (m ModelInfo) encode() string {
	b, err := json.Marshal(m)
	if err != nil {
		return "{}"
	}
	return string(b)
}

// Target is one entry of an alias's target list: either an upstream
// (Provider + UpstreamModel) or another alias (TargetAlias).
type Target struct {
	ID            int64
	Provider      *Provider // nil when TargetAlias is set
	UpstreamModel string
	Priority      int
	// TargetAlias is the referenced alias of an alias target. It is set only
	// by GetAlias/ListAliasesFull/ResolveAliasAny; ResolveAlias expands alias
	// targets into the referenced alias's upstream targets.
	TargetAlias *AliasRef
	// Alias holds the settings (timeouts, params, model info) that apply to
	// this target. ResolveAlias sets it on every target: the resolved alias
	// itself for its own targets, or the merge of the referencing and the
	// referenced aliases (referencing alias wins) for expanded targets.
	Alias *Alias
}

// AliasRef identifies an alias referenced as a target.
type AliasRef struct {
	ID      int64
	Name    string
	Enabled bool
}

// Settings returns the alias whose settings apply to the target, falling back
// to a when the target was not produced by ResolveAlias.
func (t Target) Settings(a *Alias) *Alias {
	if t.Alias != nil {
		return t.Alias
	}
	return a
}

// IsAlias reports whether the target references another alias.
func (t Target) IsAlias() bool { return t.TargetAlias != nil }

// Store wraps the database.
type Store struct {
	db        *sql.DB
	secretKey []byte
}

// New returns a Store. secretKey decrypts provider API keys.
func New(db *sql.DB, secretKey []byte) *Store {
	return &Store{db: db, secretKey: secretKey}
}

// DB exposes the underlying database.
func (s *Store) DB() *sql.DB { return s.db }

// CandidateNames returns the names to try for a requested model, handling the
// Ollama ":latest" convention: "foo" also matches "foo:latest" and vice versa.
func CandidateNames(name string) []string {
	if strings.HasSuffix(name, ":latest") {
		return []string{name, strings.TrimSuffix(name, ":latest")}
	}
	if !strings.Contains(name, ":") {
		return []string{name, name + ":latest"}
	}
	return []string{name}
}

const aliasCols = `id, name, enabled, description, ttft_timeout_ms, idle_timeout_ms,
	max_duration_ms, fallback_on_ttft_timeout, fallback_on_queue, params_json, model_info_json, created_at`

// maxAliasDepth bounds alias-to-alias expansion (cycles are also rejected
// when saving, and skipped here).
const maxAliasDepth = 8

// ResolveAlias finds an enabled alias by public name and loads its targets with
// enabled providers. Targets that reference another (enabled) alias are
// replaced, in place, by that alias's targets, recursively; each target's
// Alias carries the merged settings that apply to it. It returns ErrNotFound
// for unknown or disabled aliases.
func (s *Store) ResolveAlias(ctx context.Context, name string) (*Alias, error) {
	var a *Alias
	for _, cand := range CandidateNames(name) {
		row := s.db.QueryRowContext(ctx, `SELECT `+aliasCols+` FROM aliases WHERE name = ?`, cand)
		got, err := scanAlias(row)
		if errors.Is(err, sql.ErrNoRows) {
			continue
		}
		if err != nil {
			return nil, err
		}
		a = got
		break
	}
	if a == nil || !a.Enabled {
		return nil, ErrNotFound
	}
	targets, err := s.expandTargets(ctx, a.ID, a, true, map[int64]bool{a.ID: true}, 0)
	if err != nil {
		return nil, err
	}
	a.Targets = targets
	return a, nil
}

// ExpandAlias returns the upstream targets a request to a would try, in order,
// like ResolveAlias but including targets whose provider is disabled. Used to
// show the effective target list in the admin UI.
func (s *Store) ExpandAlias(ctx context.Context, a *Alias) ([]Target, error) {
	return s.expandTargets(ctx, a.ID, a, false, map[int64]bool{a.ID: true}, 0)
}

// expandTargets returns the upstream targets of alias id, expanding alias
// targets. eff is the settings for id's own targets.
func (s *Store) expandTargets(ctx context.Context, id int64, eff *Alias, enabledOnly bool, seen map[int64]bool, depth int) ([]Target, error) {
	ts, err := s.targets(ctx, id, enabledOnly)
	if err != nil {
		return nil, err
	}
	var out []Target
	for _, t := range ts {
		if !t.IsAlias() {
			t.Alias = eff
			out = append(out, t)
			continue
		}
		ref := t.TargetAlias
		if !ref.Enabled || seen[ref.ID] || depth >= maxAliasDepth {
			continue
		}
		inner, err := scanAlias(s.db.QueryRowContext(ctx, `SELECT `+aliasCols+` FROM aliases WHERE id = ?`, ref.ID))
		if errors.Is(err, sql.ErrNoRows) {
			continue
		}
		if err != nil {
			return nil, err
		}
		seen[ref.ID] = true
		sub, err := s.expandTargets(ctx, inner.ID, MergeAlias(eff, inner), enabledOnly, seen, depth+1)
		delete(seen, ref.ID)
		if err != nil {
			return nil, err
		}
		out = append(out, sub...)
	}
	return out, nil
}

// MergeAlias returns the settings for targets that outer reaches through
// inner: inner's settings with every field outer sets taking precedence. The
// result is named after inner.
func MergeAlias(outer, inner *Alias) *Alias {
	m := *inner
	m.Targets = nil
	if outer.TTFTTimeout != nil {
		m.TTFTTimeout = outer.TTFTTimeout
	}
	if outer.IdleTimeout != nil {
		m.IdleTimeout = outer.IdleTimeout
	}
	if outer.MaxDuration != nil {
		m.MaxDuration = outer.MaxDuration
	}
	if outer.FallbackOnTTFTTimeout != nil {
		m.FallbackOnTTFTTimeout = outer.FallbackOnTTFTTimeout
	}
	if outer.FallbackOnQueue != nil {
		m.FallbackOnQueue = outer.FallbackOnQueue
	}
	m.Params = prm.Merge(outer.Params, inner.Params)
	m.ModelInfo = inner.ModelInfo.merge(outer.ModelInfo)
	return &m
}

// ListAliases returns all aliases (without targets), ordered by name.
func (s *Store) ListAliases(ctx context.Context, enabledOnly bool) ([]*Alias, error) {
	q := `SELECT ` + aliasCols + ` FROM aliases`
	if enabledOnly {
		q += ` WHERE enabled = 1`
	}
	q += ` ORDER BY name`
	rows, err := s.db.QueryContext(ctx, q)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*Alias
	for rows.Next() {
		a, err := scanAlias(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

type scanner interface{ Scan(...any) error }

func scanAlias(r scanner) (*Alias, error) {
	var (
		a                Alias
		enabled          int
		ttft, idle, maxd sql.NullInt64
		fallback         sql.NullInt64
		fallbackQueue    sql.NullInt64
		params           string
		modelInfo        string
		createdAt        int64
	)
	if err := r.Scan(&a.ID, &a.Name, &enabled, &a.Description, &ttft, &idle, &maxd,
		&fallback, &fallbackQueue, &params, &modelInfo, &createdAt); err != nil {
		return nil, err
	}
	a.Enabled = enabled != 0
	a.TTFTTimeout = msPtr(ttft)
	a.IdleTimeout = msPtr(idle)
	a.MaxDuration = msPtr(maxd)
	if fallback.Valid {
		b := fallback.Int64 != 0
		a.FallbackOnTTFTTimeout = &b
	}
	if fallbackQueue.Valid {
		b := fallbackQueue.Int64 != 0
		a.FallbackOnQueue = &b
	}
	a.Params = json.RawMessage(params)
	_ = json.Unmarshal([]byte(modelInfo), &a.ModelInfo) // invalid JSON = no overrides
	a.CreatedAt = time.UnixMilli(createdAt)
	return &a, nil
}

const providerCols = `p.id, p.name, p.type, p.base_url, p.api_key_enc, p.supports_anthropic,
	p.connect_timeout_ms, p.queue_timeout_ms, p.ttft_timeout_ms, p.idle_timeout_ms,
	p.max_duration_ms, p.max_concurrency, p.enabled, p.health_status, p.health_error,
	p.health_checked_at, p.models_json, p.created_at, p.updated_at, p.use_max_tokens, p.fill_reasoning_content,
	p.prompt_progress`

// targets loads an alias's target list in priority order. Upstream targets
// whose provider is disabled are skipped when enabledProvidersOnly is set.
func (s *Store) targets(ctx context.Context, aliasID int64, enabledProvidersOnly bool) ([]Target, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT t.id, t.provider_id, t.upstream_model, t.priority,
		t.target_alias_id, ta.name, ta.enabled
		FROM alias_targets t LEFT JOIN aliases ta ON ta.id = t.target_alias_id
		WHERE t.alias_id = ? ORDER BY t.priority, t.id`, aliasID)
	if err != nil {
		return nil, err
	}
	type row struct {
		t          Target
		providerID sql.NullInt64
	}
	var list []row
	for rows.Next() {
		var r row
		var refID sql.NullInt64
		var refName sql.NullString
		var refEnabled sql.NullInt64
		if err := rows.Scan(&r.t.ID, &r.providerID, &r.t.UpstreamModel, &r.t.Priority, &refID, &refName, &refEnabled); err != nil {
			rows.Close()
			return nil, err
		}
		if refID.Valid {
			r.t.TargetAlias = &AliasRef{ID: refID.Int64, Name: refName.String, Enabled: refEnabled.Int64 != 0}
		}
		list = append(list, r)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	var out []Target
	providers := map[int64]*Provider{}
	for _, r := range list {
		if r.providerID.Valid {
			p, ok := providers[r.providerID.Int64]
			if !ok {
				if p, err = s.GetProvider(ctx, r.providerID.Int64); err != nil {
					return nil, err
				}
				providers[p.ID] = p
			}
			if enabledProvidersOnly && !p.Enabled {
				continue
			}
			r.t.Provider = p
		}
		out = append(out, r.t)
	}
	return out, nil
}

// GetProvider loads one provider.
func (s *Store) GetProvider(ctx context.Context, id int64) (*Provider, error) {
	p, dest := s.providerDest()
	err := s.db.QueryRowContext(ctx, `SELECT `+providerCols+` FROM providers p WHERE p.id = ?`, id).Scan(dest...)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	if err := p.finish(s.secretKey); err != nil {
		return nil, err
	}
	return p.Provider, nil
}

type providerScan struct {
	*Provider
	apiKeyEnc                                []byte
	supportsAnthropic, enabled               int
	useMaxTokens, fillReasoning, promptProg  int
	connect, queue, ttft, idle, maxd, maxcon sql.NullInt64
	hStatus, hError, models                  sql.NullString
	hChecked                                 sql.NullInt64
	created, updated                         int64
}

func (s *Store) providerDest() (*providerScan, []any) {
	p := &providerScan{Provider: &Provider{}}
	return p, []any{&p.ID, &p.Name, &p.Type, &p.BaseURL, &p.apiKeyEnc, &p.supportsAnthropic,
		&p.connect, &p.queue, &p.ttft, &p.idle, &p.maxd, &p.maxcon, &p.enabled,
		&p.hStatus, &p.hError, &p.hChecked, &p.models, &p.created, &p.updated,
		&p.useMaxTokens, &p.fillReasoning, &p.promptProg}
}

func (p *providerScan) finish(key []byte) error {
	p.SupportsAnthropic = p.supportsAnthropic != 0
	p.Enabled = p.enabled != 0
	p.UseMaxTokens, p.FillReasoningContent = p.useMaxTokens != 0, p.fillReasoning != 0
	p.PromptProgress = p.promptProg != 0
	p.ConnectTimeout = msPtr(p.connect)
	p.QueueTimeout = msPtr(p.queue)
	p.TTFTTimeout = msPtr(p.ttft)
	p.IdleTimeout = msPtr(p.idle)
	p.MaxDuration = msPtr(p.maxd)
	p.MaxConcurrency = int(p.maxcon.Int64)
	p.HealthStatus, p.HealthError, p.ModelsJSON = p.hStatus.String, p.hError.String, p.models.String
	p.HealthCheckedAt = msTime(p.hChecked)
	p.CreatedAt, p.UpdatedAt = time.UnixMilli(p.created), time.UnixMilli(p.updated)
	if len(p.apiKeyEnc) > 0 {
		k, err := secret.Decrypt(key, p.apiKeyEnc)
		if err != nil {
			return fmt.Errorf("provider %q api key: %w", p.Name, err)
		}
		p.APIKey = k
	}
	return nil
}

func msPtr(v sql.NullInt64) *time.Duration {
	if !v.Valid {
		return nil
	}
	d := time.Duration(v.Int64) * time.Millisecond
	return &d
}
