package admin

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"

	"llmgw/internal/store"
	"llmgw/internal/timeouts"
)

func (a *API) registerAliases(mux *http.ServeMux) {
	mux.HandleFunc("GET /admin/api/aliases", a.protected(a.listAliases))
	mux.HandleFunc("POST /admin/api/aliases", a.protected(a.createAlias))
	mux.HandleFunc("GET /admin/api/aliases/guessed-contexts", a.protected(a.guessedContexts))
	mux.HandleFunc("GET /admin/api/aliases/{id}", a.protected(a.getAlias))
	mux.HandleFunc("PATCH /admin/api/aliases/{id}", a.protected(a.updateAlias))
	mux.HandleFunc("DELETE /admin/api/aliases/{id}", a.protected(a.deleteAlias))
}

// targetJSON is one entry of an alias's target list: an upstream (provider_*,
// upstream_model) or, with type "alias", another alias (alias_*).
type targetJSON struct {
	Type            string `json:"type"` // provider | alias
	ProviderID      int64  `json:"provider_id,omitempty"`
	ProviderName    string `json:"provider_name,omitempty"`
	ProviderType    string `json:"provider_type,omitempty"`
	ProviderEnabled bool   `json:"provider_enabled"`
	UpstreamModel   string `json:"upstream_model,omitempty"`
	AliasID         int64  `json:"alias_id,omitempty"`
	AliasName       string `json:"alias_name,omitempty"`
	AliasEnabled    bool   `json:"alias_enabled,omitempty"`
}

// effectiveJSON is one upstream a request would try, in order, after alias
// targets are expanded.
type effectiveJSON struct {
	ProviderID            int64     `json:"provider_id"`
	ProviderName          string    `json:"provider_name"`
	ProviderEnabled       bool      `json:"provider_enabled"`
	UpstreamModel         string    `json:"upstream_model"`
	ViaAlias              string    `json:"via_alias,omitempty"`
	ConnectTimeout        valueJSON `json:"connect_timeout"`
	QueueTimeout          valueJSON `json:"queue_timeout"`
	TTFTTimeout           valueJSON `json:"ttft_timeout"`
	IdleTimeout           valueJSON `json:"idle_timeout"`
	MaxDuration           valueJSON `json:"max_duration"`
	FallbackOnTTFTTimeout bool      `json:"fallback_on_ttft_timeout"`
	FallbackOnQueue       bool      `json:"fallback_on_queue"`
}

type aliasJSON struct {
	ID                    int64           `json:"id"`
	Name                  string          `json:"name"`
	Description           string          `json:"description"`
	Enabled               bool            `json:"enabled"`
	Targets               []targetJSON    `json:"targets"`
	TTFTTimeoutMS         *int64          `json:"ttft_timeout_ms"`
	IdleTimeoutMS         *int64          `json:"idle_timeout_ms"`
	MaxDurationMS         *int64          `json:"max_duration_ms"`
	FallbackOnTTFTTimeout *bool           `json:"fallback_on_ttft_timeout"`
	FallbackOnQueue       *bool           `json:"fallback_on_queue"`
	Params                json.RawMessage `json:"params"`
	ModelInfo             store.ModelInfo `json:"model_info"`
	Effective             []effectiveJSON `json:"effective"`
	CreatedAt             time.Time       `json:"created_at"`
}

func (a *API) aliasToJSON(ctx context.Context, al *store.Alias, s store.Settings) aliasJSON {
	j := aliasJSON{ID: al.ID, Name: al.Name, Description: al.Description, Enabled: al.Enabled,
		Targets: []targetJSON{}, TTFTTimeoutMS: msOrNil(al.TTFTTimeout), IdleTimeoutMS: msOrNil(al.IdleTimeout),
		MaxDurationMS: msOrNil(al.MaxDuration), FallbackOnTTFTTimeout: al.FallbackOnTTFTTimeout, FallbackOnQueue: al.FallbackOnQueue,
		Params: al.Params, ModelInfo: al.ModelInfo, Effective: []effectiveJSON{}, CreatedAt: al.CreatedAt.UTC()}
	if len(j.Params) == 0 {
		j.Params = json.RawMessage("{}")
	}
	for _, t := range al.Targets {
		if t.IsAlias() {
			j.Targets = append(j.Targets, targetJSON{Type: "alias", AliasID: t.TargetAlias.ID,
				AliasName: t.TargetAlias.Name, AliasEnabled: t.TargetAlias.Enabled})
			continue
		}
		j.Targets = append(j.Targets, targetJSON{Type: "provider", ProviderID: t.Provider.ID, ProviderName: t.Provider.Name,
			ProviderType: t.Provider.Type, ProviderEnabled: t.Provider.Enabled, UpstreamModel: t.UpstreamModel})
	}
	expanded, err := a.Store.ExpandAlias(ctx, al)
	if err != nil {
		a.Log.Error("expand alias", "err", err, "alias", al.Name)
	}
	for _, t := range expanded {
		e := timeouts.Resolve(s, t.Provider, t.Settings(al))
		ej := effectiveJSON{ProviderID: t.Provider.ID, ProviderName: t.Provider.Name, ProviderEnabled: t.Provider.Enabled,
			UpstreamModel:  t.UpstreamModel,
			ConnectTimeout: val(e.Connect), QueueTimeout: val(e.Queue), TTFTTimeout: val(e.TTFT),
			IdleTimeout: val(e.Idle), MaxDuration: val(e.MaxDuration), FallbackOnTTFTTimeout: e.FallbackOnTTFT,
			FallbackOnQueue: e.FallbackOnQueue}
		if t.Alias != nil && t.Alias.ID != al.ID {
			ej.ViaAlias = t.Alias.Name
		}
		j.Effective = append(j.Effective, ej)
	}
	return j
}

func (a *API) listAliases(w http.ResponseWriter, r *http.Request, _ *actor) {
	list, err := a.Store.ListAliasesFull(r.Context())
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal", err.Error())
		return
	}
	s := a.settings(r.Context())
	out := make([]aliasJSON, 0, len(list))
	for _, al := range list {
		out = append(out, a.aliasToJSON(r.Context(), al, s))
	}
	writeJSON(w, http.StatusOK, map[string]any{"data": out})
}

// guessedContexts is separate from the alias list because it asks the upstreams.
func (a *API) guessedContexts(w http.ResponseWriter, r *http.Request, _ *actor) {
	m, err := a.GuessedContexts(r.Context())
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"data": m})
}

func (a *API) loadAlias(w http.ResponseWriter, r *http.Request) (*store.Alias, bool) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		writeError(w, http.StatusNotFound, "not_found", "alias not found")
		return nil, false
	}
	al, err := a.Store.GetAlias(r.Context(), id)
	if err != nil {
		storeErr(w, err, "alias")
		return nil, false
	}
	return al, true
}

func (a *API) getAlias(w http.ResponseWriter, r *http.Request, _ *actor) {
	if al, ok := a.loadAlias(w, r); ok {
		writeJSON(w, http.StatusOK, a.aliasToJSON(r.Context(), al, a.settings(r.Context())))
	}
}

var aliasFields = map[string]bool{
	"name": true, "description": true, "enabled": true, "targets": true, "ttft_timeout_ms": true,
	"idle_timeout_ms": true, "max_duration_ms": true, "fallback_on_ttft_timeout": true, "fallback_on_queue": true, "params": true,
	"model_info": true,
}

// ValidateModelInfo checks the alias model metadata overrides:
// {"context_length": positive integer | null, "tools" / "vision" / "pdf" / "reasoning": bool | null,
// "reasoning_efforts": [string], "default_reasoning_effort": string,
// "max_output_tokens": positive integer | null, "base_model": string}.
// A null or missing key means "detect from the upstream".
func ValidateModelInfo(raw json.RawMessage) (store.ModelInfo, error) {
	var mi store.ModelInfo
	if isNull(raw) || len(raw) == 0 {
		return mi, nil
	}
	var m map[string]json.RawMessage
	if err := json.Unmarshal(raw, &m); err != nil {
		return mi, errors.New("model_info must be an object")
	}
	for k, v := range m {
		if isNull(v) {
			continue
		}
		switch k {
		case "context_length", "max_output_tokens":
			var n int
			if err := json.Unmarshal(v, &n); err != nil || n <= 0 {
				return mi, errors.New("model_info." + k + " must be a positive integer or null")
			}
			if k == "context_length" {
				mi.ContextLength = &n
			} else {
				mi.MaxOutputTokens = &n
			}
		case "reasoning_efforts":
			if err := json.Unmarshal(v, &mi.ReasoningEfforts); err != nil {
				return mi, errors.New("model_info.reasoning_efforts must be an array of strings or null")
			}
			for i, e := range mi.ReasoningEfforts {
				if e == "" || strings.TrimSpace(e) != e || slices.Contains(mi.ReasoningEfforts[:i], e) {
					return mi, errors.New("model_info.reasoning_efforts must be distinct names without surrounding spaces")
				}
			}
		case "default_reasoning_effort", "base_model":
			var s string
			if err := json.Unmarshal(v, &s); err != nil {
				return mi, errors.New("model_info." + k + " must be a string or null")
			}
			s = strings.TrimSpace(s)
			if k == "base_model" {
				mi.BaseModel = s
			} else {
				mi.DefaultReasoningEffort = s
			}
		case "tools", "vision", "pdf", "reasoning":
			var b bool
			if err := json.Unmarshal(v, &b); err != nil {
				return mi, errors.New("model_info." + k + " must be a boolean or null")
			}
			switch k {
			case "tools":
				mi.Tools = &b
			case "vision":
				mi.Vision = &b
			case "reasoning":
				mi.Reasoning = &b
			default:
				mi.PDF = &b
			}
		default:
			return mi, errors.New("unknown model_info key " + strconv.Quote(k) + " (use context_length, max_output_tokens, tools, vision, pdf, reasoning, reasoning_efforts, default_reasoning_effort, base_model)")
		}
	}
	if d := mi.DefaultReasoningEffort; d != "" && len(mi.ReasoningEfforts) > 0 && !slices.Contains(mi.ReasoningEfforts, d) {
		return mi, errors.New("model_info.default_reasoning_effort must be one of reasoning_efforts")
	}
	return mi, nil
}

// ValidateParams checks the alias parameter rules:
// {"defaults": {...}, "overrides": {...}, "system_prompt": {"mode": "prepend"|"replace", "text": "..."}}
func ValidateParams(raw json.RawMessage) (json.RawMessage, error) {
	if isNull(raw) || len(raw) == 0 {
		return json.RawMessage("{}"), nil
	}
	var p map[string]json.RawMessage
	if err := json.Unmarshal(raw, &p); err != nil {
		return nil, errors.New("params must be an object")
	}
	for k, v := range p {
		switch k {
		case "defaults", "overrides":
			var m map[string]any
			if err := json.Unmarshal(v, &m); err != nil {
				return nil, errors.New("params." + k + " must be an object")
			}
			for _, name := range []string{"truncate", "shift"} {
				if x, ok := m[name]; ok {
					if _, isBool := x.(bool); !isBool {
						return nil, errors.New("params." + k + "." + name + " must be a boolean")
					}
				}
			}
		case "system_prompt":
			if isNull(v) {
				continue
			}
			var sp struct {
				Mode string `json:"mode"`
				Text string `json:"text"`
			}
			if err := json.Unmarshal(v, &sp); err != nil || (sp.Mode != "prepend" && sp.Mode != "replace") {
				return nil, errors.New(`params.system_prompt must be {"mode": "prepend"|"replace", "text": "..."}`)
			}
		default:
			return nil, errors.New("unknown params key " + strconv.Quote(k) + " (use defaults, overrides, system_prompt)")
		}
	}
	return raw, nil
}

func validAliasName(s string) bool {
	if s == "" || len(s) > 200 {
		return false
	}
	for _, r := range s {
		if unicode.IsSpace(r) || unicode.IsControl(r) {
			return false
		}
	}
	return true
}

func (a *API) applyAliasInput(r *http.Request, al *store.Alias, raw map[string]json.RawMessage) (bool, []string, error) {
	replaceTargets := false
	var changed []string
	for f := range raw {
		if !aliasFields[f] {
			return false, nil, errors.New("unknown field " + strconv.Quote(f))
		}
	}
	for f, v := range raw {
		switch f {
		case "name":
			var s string
			_ = json.Unmarshal(v, &s)
			s = strings.TrimSpace(s)
			if !validAliasName(s) {
				return false, nil, errors.New("name must be 1-200 characters without spaces")
			}
			al.Name = s
		case "description":
			if json.Unmarshal(v, &al.Description) != nil {
				return false, nil, errors.New("description must be a string")
			}
		case "enabled":
			if json.Unmarshal(v, &al.Enabled) != nil {
				return false, nil, errors.New("enabled must be a boolean")
			}
		case "fallback_on_ttft_timeout":
			if isNull(v) {
				al.FallbackOnTTFTTimeout = nil
				break
			}
			var b bool
			if json.Unmarshal(v, &b) != nil {
				return false, nil, errors.New("fallback_on_ttft_timeout must be a boolean or null")
			}
			al.FallbackOnTTFTTimeout = &b
		case "fallback_on_queue":
			if isNull(v) {
				al.FallbackOnQueue = nil
				break
			}
			var b bool
			if json.Unmarshal(v, &b) != nil {
				return false, nil, errors.New("fallback_on_queue must be a boolean or null")
			}
			al.FallbackOnQueue = &b
		case "params":
			p, err := ValidateParams(v)
			if err != nil {
				return false, nil, err
			}
			al.Params = p
		case "model_info":
			mi, err := ValidateModelInfo(v)
			if err != nil {
				return false, nil, err
			}
			al.ModelInfo = mi
		case "targets":
			ts, err := a.parseTargets(r, al, v)
			if err != nil {
				return false, nil, err
			}
			al.Targets = ts
			replaceTargets = true
		default:
			d, err := optDuration(f, v)
			if err != nil {
				return false, nil, err
			}
			switch f {
			case "ttft_timeout_ms":
				al.TTFTTimeout = d
			case "idle_timeout_ms":
				al.IdleTimeout = d
			case "max_duration_ms":
				al.MaxDuration = d
			}
		}
		changed = append(changed, f)
	}
	return replaceTargets, changed, nil
}

// parseTargets decodes the targets field. Each element is an upstream
// {"provider_id", "upstream_model"} or another alias {"alias_id"} or
// {"alias": name}. An alias cannot reference itself, directly or indirectly.
func (a *API) parseTargets(r *http.Request, al *store.Alias, v json.RawMessage) ([]store.Target, error) {
	var ts []struct {
		ProviderID    int64  `json:"provider_id"`
		UpstreamModel string `json:"upstream_model"`
		AliasID       int64  `json:"alias_id"`
		Alias         string `json:"alias"`
	}
	if err := json.Unmarshal(v, &ts); err != nil {
		return nil, errors.New("targets must be an array of {provider_id, upstream_model} or {alias_id}")
	}
	if len(ts) == 0 {
		return nil, errors.New("at least one target is required")
	}
	ctx := r.Context()
	var out []store.Target
	for i, t := range ts {
		at := "targets[" + strconv.Itoa(i) + "]"
		if t.AliasID != 0 || t.Alias != "" {
			if t.ProviderID != 0 || t.UpstreamModel != "" {
				return nil, errors.New(at + ": specify either alias_id or provider_id/upstream_model, not both")
			}
			var ref *store.Alias
			var err error
			if t.AliasID != 0 {
				ref, err = a.Store.GetAlias(ctx, t.AliasID)
			} else {
				ref, err = a.Store.ResolveAliasAny(ctx, strings.TrimSpace(t.Alias))
			}
			if err != nil {
				return nil, errors.New(at + ": alias not found")
			}
			if al.ID != 0 {
				if ref.ID == al.ID {
					return nil, errors.New(at + ": an alias cannot target itself")
				}
				loop, err := a.Store.AliasReaches(ctx, ref.ID, al.ID)
				if err != nil {
					return nil, err
				}
				if loop {
					return nil, errors.New(at + ": alias " + strconv.Quote(ref.Name) + " already targets this alias (circular reference)")
				}
			}
			out = append(out, store.Target{TargetAlias: &store.AliasRef{ID: ref.ID, Name: ref.Name, Enabled: ref.Enabled}, Priority: i})
			continue
		}
		if strings.TrimSpace(t.UpstreamModel) == "" {
			return nil, errors.New(at + ".upstream_model is required")
		}
		p, err := a.Store.GetProvider(ctx, t.ProviderID)
		if err != nil {
			return nil, errors.New(at + ": provider " + strconv.FormatInt(t.ProviderID, 10) + " not found")
		}
		out = append(out, store.Target{Provider: p, UpstreamModel: strings.TrimSpace(t.UpstreamModel), Priority: i})
	}
	return out, nil
}

func (a *API) createAlias(w http.ResponseWriter, r *http.Request, act *actor) {
	raw, ok := decodeObject(w, r)
	if !ok {
		return
	}
	for _, req := range []string{"name", "targets"} {
		if _, ok := raw[req]; !ok {
			writeError(w, http.StatusBadRequest, "invalid_request", req+" is required")
			return
		}
	}
	al := &store.Alias{Enabled: true, Params: json.RawMessage("{}")}
	if _, _, err := a.applyAliasInput(r, al, raw); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}
	if err := a.Store.CreateAlias(r.Context(), al); err != nil {
		storeErr(w, err, "alias")
		return
	}
	a.audit(r, act.Name, "alias.create", "alias", strconv.FormatInt(al.ID, 10), map[string]any{"name": al.Name})
	al, _ = a.Store.GetAlias(r.Context(), al.ID)
	writeJSON(w, http.StatusCreated, a.aliasToJSON(r.Context(), al, a.settings(r.Context())))
}

func (a *API) updateAlias(w http.ResponseWriter, r *http.Request, act *actor) {
	al, ok := a.loadAlias(w, r)
	if !ok {
		return
	}
	raw, ok := decodeObject(w, r)
	if !ok {
		return
	}
	replace, changed, err := a.applyAliasInput(r, al, raw)
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}
	if err := a.Store.UpdateAlias(r.Context(), al, replace); err != nil {
		storeErr(w, err, "alias")
		return
	}
	a.audit(r, act.Name, "alias.update", "alias", strconv.FormatInt(al.ID, 10), map[string]any{"name": al.Name, "fields": changed})
	al, _ = a.Store.GetAlias(r.Context(), al.ID)
	writeJSON(w, http.StatusOK, a.aliasToJSON(r.Context(), al, a.settings(r.Context())))
}

func (a *API) deleteAlias(w http.ResponseWriter, r *http.Request, act *actor) {
	al, ok := a.loadAlias(w, r)
	if !ok {
		return
	}
	if err := a.Store.DeleteAlias(r.Context(), al.ID); err != nil {
		if errors.Is(err, store.ErrInUse) {
			names, _ := a.Store.AliasReferrers(r.Context(), al.ID)
			writeError(w, http.StatusConflict, "in_use", "alias is a target of other aliases: "+strings.Join(names, ", "))
			return
		}
		storeErr(w, err, "alias")
		return
	}
	a.audit(r, act.Name, "alias.delete", "alias", strconv.FormatInt(al.ID, 10), map[string]any{"name": al.Name})
	w.WriteHeader(http.StatusNoContent)
}
