package admin

import (
	"encoding/json"
	"net/http"
	"strconv"

	"llmgw/internal/gateway"
	"llmgw/internal/reqlog"
)

func (a *API) registerLive(mux *http.ServeMux) {
	mux.HandleFunc("GET /admin/api/live", a.protected(a.listLive))
	mux.HandleFunc("GET /admin/api/live/{id}", a.protected(a.getLive))
	mux.HandleFunc("GET /admin/api/live/{id}/request", a.protected(a.getLiveRequest))
}

// liveProvider is a provider's load: requests holding or waiting for a slot.
type liveProvider struct {
	ID             int64  `json:"id"`
	Name           string `json:"name"`
	Type           string `json:"type"`
	Enabled        bool   `json:"enabled"`
	HealthStatus   string `json:"health_status"`
	MaxConcurrency int    `json:"max_concurrency"` // 0 = unlimited
	Active         int    `json:"active"`
	Queued         int    `json:"queued"`
}

// listLive returns what every provider is doing right now.
func (a *API) listLive(w http.ResponseWriter, r *http.Request, _ *actor) {
	provs, err := a.Store.ListProviders(r.Context())
	if err != nil {
		a.Log.Error("list providers", "err", err)
		writeError(w, http.StatusInternalServerError, "internal", "internal error")
		return
	}
	reqs := a.Live.Snapshot(a.Clock.Now())
	active, queued := map[int64]int{}, map[int64]int{}
	for _, q := range reqs {
		switch q.Phase {
		case gateway.LiveQueueProvider:
			queued[q.ProviderID]++
		case gateway.LiveConnecting, gateway.LiveWaiting, gateway.LivePrompt, gateway.LiveGenerating:
			active[q.ProviderID]++
		}
	}
	out := make([]liveProvider, 0, len(provs))
	for _, p := range provs {
		out = append(out, liveProvider{ID: p.ID, Name: p.Name, Type: p.Type, Enabled: p.Enabled,
			HealthStatus: p.HealthStatus, MaxConcurrency: p.MaxConcurrency, Active: active[p.ID], Queued: queued[p.ID]})
	}
	writeJSON(w, http.StatusOK, map[string]any{"providers": out, "requests": reqs})
}

func (a *API) getLive(w http.ResponseWriter, r *http.Request, _ *actor) {
	id, _ := strconv.ParseInt(r.PathValue("id"), 10, 64)
	d, ok := a.Live.Detail(id, a.Clock.Now())
	if !ok {
		writeError(w, http.StatusNotFound, "not_found", "request is not in progress")
		return
	}
	writeJSON(w, http.StatusOK, d)
}

// getLiveRequest returns the request body as the request log would store it.
// It is separate from getLive because it can be large and does not change.
func (a *API) getLiveRequest(w http.ResponseWriter, r *http.Request, _ *actor) {
	id, _ := strconv.ParseInt(r.PathValue("id"), 10, 64)
	body, ok := a.Live.RequestBody(id)
	if !ok {
		writeError(w, http.StatusNotFound, "not_found", "request is not in progress")
		return
	}
	s, err := a.Store.Settings(r.Context())
	if err != nil {
		a.Log.Error("load settings", "err", err)
		writeError(w, http.StatusInternalServerError, "internal", "internal error")
		return
	}
	out := map[string]any{"request_body": json.RawMessage("null"), "body_truncated": false}
	if len(body) > 0 {
		text, cut := reqlog.Sanitize(body, s.LogBodyMaxBytes)
		out["request_body"], out["body_truncated"] = bodyJSON(&text), cut
	}
	writeJSON(w, http.StatusOK, out)
}
