package server

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// aliasRef adds a target to alias id that references alias ref.
func (h *harness) aliasRef(id, ref int64, priority int) {
	h.exec(`INSERT INTO alias_targets(alias_id, target_alias_id, priority) VALUES (?, ?, ?)`, id, ref, priority)
}

func TestAliasTargetsAnotherAlias(t *testing.T) {
	h := newHarness(t)
	failing := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(500)
		io.WriteString(w, `{"error":"boom"}`)
	}))
	defer failing.Close()
	var got map[string]any
	ok := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = nil
		json.NewDecoder(r.Body).Decode(&got)
		writeLines(w, ollamaText("ok"), ollamaDone)
	}))
	defer ok.Close()

	base := h.alias("base", tgt{h.provider("ok", "ollama", ok.URL), "inner-model"})
	h.exec(`UPDATE aliases SET ttft_timeout_ms = 1234, params_json = ? WHERE id = ?`,
		`{"defaults":{"temperature":0.3,"top_k":5},"overrides":{"num_ctx":4096},"system_prompt":{"mode":"prepend","text":"from base"}}`, base)
	outer := h.alias("outer", tgt{h.provider("failing", "ollama", failing.URL), "outer-model"})
	h.aliasRef(outer, base, 1)
	h.exec(`UPDATE aliases SET params_json = ? WHERE id = ?`, `{"defaults":{"temperature":0.9},"overrides":{"num_ctx":8192}}`, outer)

	resp, b := h.mustPost("/v1/chat/completions", strings.Replace(body(""), `"local"`, `"outer"`, 1))
	if resp.StatusCode != 200 || !strings.Contains(b, `"content":"ok"`) {
		t.Fatalf("status %d: %s", resp.StatusCode, b)
	}
	// base's settings apply, with outer's taking precedence.
	opts, _ := got["options"].(map[string]any)
	if got["model"] != "inner-model" || opts["temperature"] != 0.9 || opts["top_k"] != 5.0 || opts["num_ctx"] != 8192.0 {
		t.Errorf("upstream request = %v", got)
	}
	msgs, _ := got["messages"].([]any)
	if len(msgs) == 0 || msgs[0].(map[string]any)["role"] != "system" || msgs[0].(map[string]any)["content"] != "from base" {
		t.Errorf("messages = %v", msgs)
	}
	rec := h.record()
	if rec.Alias != "outer" || len(rec.Attempts) != 2 || rec.Attempts[0].ViaAlias != "" ||
		rec.Attempts[1].ViaAlias != "base" || rec.Attempts[1].Result != "ok" {
		t.Errorf("record alias=%s attempts=%+v", rec.Alias, rec.Attempts)
	}

	// A disabled referenced alias contributes no targets.
	h.exec(`UPDATE aliases SET enabled = 0 WHERE id = ?`, base)
	resp, b = h.mustPost("/v1/chat/completions", strings.Replace(body(""), `"local"`, `"outer"`, 1))
	if resp.StatusCode == 200 {
		t.Errorf("disabled inner alias was used: %s", b)
	}
	h.record()
	h.exec(`UPDATE aliases SET enabled = 1 WHERE id = ?`, base)

	// A cycle written directly to the DB is skipped instead of looping.
	h.aliasRef(base, outer, 1)
	resp, b = h.mustPost("/v1/chat/completions", strings.Replace(body(""), `"local"`, `"base"`, 1))
	if resp.StatusCode != 200 {
		t.Fatalf("cycle: %d %s", resp.StatusCode, b)
	}
	if rec := h.record(); len(rec.Attempts) != 1 {
		t.Errorf("cycle attempts = %+v", rec.Attempts)
	}
}

func TestAdminAliasTargets(t *testing.T) {
	_, a := newAdminHarness(t, nil)
	a.login(adminPassword)
	up := fakeOllama(t, "x")
	_, o := a.do("POST", "/admin/api/providers", `{"name":"one","type":"ollama","base_url":"`+up.URL+`"}`)
	pid := itoa(int64(o["provider"].(map[string]any)["id"].(float64)))

	_, base := a.do("POST", "/admin/api/aliases", `{"name":"base","targets":[{"provider_id":`+pid+`,"upstream_model":"m1"}],"ttft_timeout_ms":5000}`)
	baseID := itoa(int64(base["id"].(float64)))
	resp, outer := a.do("POST", "/admin/api/aliases", `{"name":"outer","targets":[{"alias":"base"},{"provider_id":`+pid+`,"upstream_model":"m2"}]}`)
	if resp.StatusCode != 201 {
		t.Fatalf("create: %d %v", resp.StatusCode, outer)
	}
	outerID := itoa(int64(outer["id"].(float64)))
	t0 := outer["targets"].([]any)[0].(map[string]any)
	if t0["type"] != "alias" || t0["alias_name"] != "base" || t0["alias_id"].(float64) != base["id"].(float64) {
		t.Errorf("targets = %v", outer["targets"])
	}
	effs := outer["effective"].([]any)
	e0, e1 := effs[0].(map[string]any), effs[1].(map[string]any)
	if len(effs) != 2 || e0["upstream_model"] != "m1" || e0["via_alias"] != "base" ||
		e0["ttft_timeout"].(map[string]any)["ms"].(float64) != 5000 || e1["upstream_model"] != "m2" || e1["via_alias"] != nil {
		t.Errorf("effective = %v", effs)
	}

	for name, b := range map[string]string{
		"self":        `{"targets":[{"alias_id":` + outerID + `}]}`,
		"both kinds":  `{"targets":[{"alias_id":` + baseID + `,"provider_id":` + pid + `}]}`,
		"unknown ref": `{"targets":[{"alias":"nope"}]}`,
	} {
		if resp, out := a.do("PATCH", "/admin/api/aliases/"+outerID, b); resp.StatusCode != 400 {
			t.Errorf("%s: %d %v", name, resp.StatusCode, out)
		}
	}
	// base -> outer would close a loop.
	if resp, out := a.do("PATCH", "/admin/api/aliases/"+baseID, `{"targets":[{"alias_id":`+outerID+`}]}`); resp.StatusCode != 400 ||
		!strings.Contains(out["error"].(map[string]any)["message"].(string), "circular") {
		t.Errorf("cycle: %d %v", resp.StatusCode, out)
	}
	// A referenced alias cannot be deleted.
	if resp, out := a.do("DELETE", "/admin/api/aliases/"+baseID, ""); resp.StatusCode != 409 ||
		!strings.Contains(out["error"].(map[string]any)["message"].(string), "outer") {
		t.Errorf("delete referenced: %d %v", resp.StatusCode, out)
	}
	if resp, _ := a.do("DELETE", "/admin/api/aliases/"+outerID, ""); resp.StatusCode != 204 {
		t.Errorf("delete outer: %d", resp.StatusCode)
	}
	if resp, _ := a.do("DELETE", "/admin/api/aliases/"+baseID, ""); resp.StatusCode != 204 {
		t.Errorf("delete base after outer: %d", resp.StatusCode)
	}
}
