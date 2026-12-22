package upstream

import (
	"encoding/json"
	"slices"

	"llmgw/internal/chat"
)

// ThinkSupport describes the values an Ollama model accepts for "think".
type ThinkSupport struct {
	Supported bool     // the model can think
	Off       bool     // thinking can be turned off
	Levels    []string // named levels, weakest first; none = on/off only
	Default   string   // as a reasoning effort; "" = unknown
	// Guessed marks a thinking model whose accepted values Ollama does not
	// list. It is offered as on/off only.
	Guessed bool
}

// Efforts lists the reasoning efforts to offer to clients. A model without
// levels gets "high" for "on".
func (s *ThinkSupport) Efforts() []string {
	if s == nil || !s.Supported {
		return nil
	}
	var out []string
	if s.Off {
		out = append(out, "none")
	}
	if len(s.Levels) == 0 {
		return append(out, "high")
	}
	return append(out, s.Levels...)
}

// effortRank orders the known efforts by strength.
var effortRank = map[string]int{"minimal": 0, "low": 1, "medium": 2, "high": 3, "xhigh": 4, "max": 5}

// thinkFor returns the "think" value for a request, or nil when the field must
// not be sent. s == nil means the model's controls are unknown.
func (s *ThinkSupport) thinkFor(t *chat.Think) json.RawMessage {
	switch {
	case t == nil:
		return nil
	case !t.Enabled || t.Effort == "none":
		return json.RawMessage(`false`)
	case s != nil && !s.Supported:
		return nil // Ollama rejects think for these models with 400
	case t.Effort == "":
		return json.RawMessage(`true`)
	}
	// Levels every Ollama version accepts, also for models that only know on/off.
	levels := []string{"low", "medium", "high"}
	if s != nil && !s.Guessed {
		if len(s.Levels) == 0 {
			return json.RawMessage(`true`)
		}
		levels = s.Levels
	}
	b, _ := json.Marshal(nearestEffort(t.Effort, levels))
	return b
}

// nearestEffort returns the level closest in strength to effort, preferring the
// stronger one on a tie. An effort without a known strength is returned
// unchanged, so the upstream can judge it.
func nearestEffort(effort string, levels []string) string {
	want, ok := effortRank[effort]
	if !ok || slices.Contains(levels, effort) {
		return effort
	}
	best, bestDist, bestRank := effort, -1, 0
	for _, l := range levels {
		r, ok := effortRank[l]
		if !ok {
			continue
		}
		dist := max(r-want, want-r)
		if bestDist < 0 || dist < bestDist || (dist == bestDist && r > bestRank) {
			best, bestDist, bestRank = l, dist, r
		}
	}
	return best
}
