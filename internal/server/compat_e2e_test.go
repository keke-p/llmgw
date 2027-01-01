package server

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	"llmgw/internal/store"
)

// Compatibility with clients that decide how to talk to a model from its
// reported metadata and from error codes (OpenCode, Claude Code, ...).

// liteLLMInfo returns GET /v1/model/info entries by model name, and the body.
func liteLLMInfo(t *testing.T, h *harness) (map[string]map[string]any, string) {
	t.Helper()
	resp, b := h.get("/v1/model/info", h.key)
	var res struct {
		Data []map[string]any `json:"data"`
	}
	if err := json.Unmarshal([]byte(b), &res); err != nil || resp.StatusCode != 200 {
		t.Fatalf("%d %v: %s", resp.StatusCode, err, b)
	}
	out := map[string]map[string]any{}
	for _, d := range res.Data {
		out[d["model_name"].(string)] = d
	}
	return out, b
}

// showUpstream is an Ollama mock: /api/show answers from shows (by model) and
// /api/chat records the request body in got.
func showUpstream(t *testing.T, shows map[string]string, got *map[string]any) *httptest.Server {
	t.Helper()
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var q map[string]any
		_ = json.NewDecoder(r.Body).Decode(&q)
		switch r.URL.Path {
		case "/api/show":
			name, _ := q["model"].(string)
			if s, ok := shows[name]; ok {
				io.WriteString(w, s)
				return
			}
			http.Error(w, `{"error":"model not found"}`, 404)
		case "/api/ps":
			io.WriteString(w, `{"models":[]}`)
		case "/api/chat":
			if got != nil {
				*got = q
			}
			writeLines(w, ollamaText("ok"), ollamaDone)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(up.Close)
	return up
}

var thinkingShows = map[string]string{
	"levels":   `{"capabilities":["completion","tools","thinking"],"thinking":{"values":[false,"low","medium","high"],"default":"medium"}}`,
	"max":      `{"capabilities":["completion","tools","thinking"],"thinking":{"values":["low","high","max"],"default":"high"}}`,
	"bool":     `{"capabilities":["completion","tools","thinking"],"thinking":{"values":[false,true],"default":true}}`,
	"off":      `{"capabilities":["completion","tools"],"thinking":{"values":[false],"default":false}}`,
	"old":      `{"capabilities":["completion","tools","thinking"]}`, // Ollama without the "thinking" object
	"nothink":  `{"capabilities":["completion","tools"]}`,
	"metaless": `{}`,
}

// ---- model info ----

func TestModelInfoReasoning(t *testing.T) {
	h := newHarness(t)
	up := showUpstream(t, thinkingShows, nil)
	ol := h.provider("ol", "ollama", up.URL)
	for m := range thinkingShows {
		h.alias(m, tgt{ol, m})
	}
	got, _ := liteLLMInfo(t, h)
	for _, c := range []struct {
		model     string
		reasoning any
		levels    []any // nil = must not be offered
		def       any
	}{
		{"levels", true, []any{"none", "low", "medium", "high"}, "medium"},
		{"max", true, []any{"low", "high", "max"}, "high"},
		{"bool", true, []any{"none", "high"}, "high"},
		{"off", false, nil, nil},
		{"nothink", false, nil, nil},
	} {
		t.Run(c.model, func(t *testing.T) {
			info := got[c.model]["model_info"].(map[string]any)
			if info["supports_reasoning"] != c.reasoning {
				t.Errorf("supports_reasoning = %v, want %v", info["supports_reasoning"], c.reasoning)
			}
			levels, _ := info["reasoning_effort_levels"].([]any)
			if len(levels) != len(c.levels) || (len(levels) > 0 && !reflect.DeepEqual(levels, c.levels)) {
				t.Errorf("reasoning_effort_levels = %v, want %v", levels, c.levels)
			}
			if info["default_reasoning_effort"] != c.def {
				t.Errorf("default_reasoning_effort = %v, want %v", info["default_reasoning_effort"], c.def)
			}
		})
	}
	t.Run("old", func(t *testing.T) { // the accepted values are not listed: on/off only
		if info := got["old"]["model_info"].(map[string]any); info["supports_reasoning"] != true {
			t.Errorf("supports_reasoning = %v, want true", info["supports_reasoning"])
		} else if !reflect.DeepEqual(info["reasoning_effort_levels"], []any{"none", "high"}) {
			t.Errorf("reasoning_effort_levels = %v", info["reasoning_effort_levels"])
		}
	})
}

func TestModelInfoUnknownIsNotUnsupported(t *testing.T) {
	h := newHarness(t)
	cloud := httptest.NewServer(http.NotFoundHandler()) // no LM Studio API
	defer cloud.Close()
	p := h.provider("cloud", "openai_compatible", cloud.URL+"/v1")
	h.alias("unknown", tgt{p, "m"})
	h.alias("manual", tgt{p, "m"})
	h.exec(`UPDATE aliases SET model_info_json = '{"vision":false,"pdf":true}' WHERE name = 'manual'`)
	got, _ := liteLLMInfo(t, h)
	info := got["unknown"]["model_info"].(map[string]any)
	for _, k := range []string{"supports_vision", "supports_pdf_input"} {
		if info[k] != nil {
			t.Errorf("unknown: %s = %v, want null or absent", k, info[k])
		}
	}
	if info["supports_function_calling"] != true {
		t.Errorf("unknown: tools = %v, want true", info["supports_function_calling"])
	}
	info = got["manual"]["model_info"].(map[string]any)
	if info["supports_vision"] != false || info["supports_pdf_input"] != true {
		t.Errorf("manual: %v", info)
	}
}

// Manual settings win over detection and are inherited through an alias target.
func TestModelInfoManualReasoning(t *testing.T) {
	h := newHarness(t)
	up := showUpstream(t, thinkingShows, nil)
	inner := h.alias("inner", tgt{h.provider("ol", "ollama", up.URL), "nothink"})
	h.exec(`UPDATE aliases SET model_info_json = '{"reasoning":true,"reasoning_efforts":["low","max"],"default_reasoning_effort":"low","max_output_tokens":8192,"base_model":"x/y"}' WHERE id = ?`, inner)
	outer := h.alias("outer")
	h.exec(`INSERT INTO alias_targets(alias_id, target_alias_id, upstream_model, priority) VALUES (?, ?, '', 0)`, outer, inner)
	h.exec(`UPDATE aliases SET model_info_json = '{"default_reasoning_effort":"max","max_output_tokens":4096}' WHERE id = ?`, outer)
	got, _ := liteLLMInfo(t, h)
	for name, want := range map[string][2]any{"inner": {"low", 8192.0}, "outer": {"max", 4096.0}} {
		info := got[name]["model_info"].(map[string]any)
		if info["supports_reasoning"] != true || !reflect.DeepEqual(info["reasoning_effort_levels"], []any{"low", "max"}) ||
			info["base_model"] != "x/y" || info["default_reasoning_effort"] != want[0] || info["max_output_tokens"] != want[1] {
			t.Errorf("%s: %v", name, info)
		}
	}
	if lp := got["outer"]["litellm_params"]; !reflect.DeepEqual(lp, map[string]any{"model": "nothink"}) {
		t.Errorf("litellm_params = %v", lp)
	}
}

// Guard: the list must not expose where a model is served from.
func TestModelInfoHidesProvider(t *testing.T) {
	h := newHarness(t)
	up := showUpstream(t, thinkingShows, nil)
	h.alias("a", tgt{h.provider("secret-provider-name", "ollama", up.URL), "levels"})
	got, b := liteLLMInfo(t, h)
	for _, s := range []string{"secret-provider-name", up.URL, strings.TrimPrefix(up.URL, "http://"), h.key} {
		if strings.Contains(b, s) {
			t.Errorf("leaks %q: %s", s, b)
		}
	}
	if lp, ok := got["a"]["litellm_params"].(map[string]any); ok {
		for k := range lp {
			if k != "model" {
				t.Errorf("litellm_params.%s must not be sent", k)
			}
		}
	}
}

func TestAdminModelInfoReasoningFields(t *testing.T) {
	_, a := newAdminHarness(t, nil)
	a.login(adminPassword)
	_, p := a.do("POST", "/admin/api/providers", `{"name":"p","type":"openai_compatible","base_url":"http://127.0.0.1:1"}`)
	pid := itoa(int64(p["provider"].(map[string]any)["id"].(float64)))
	resp, out := a.do("POST", "/admin/api/aliases", `{"name":"x","targets":[{"provider_id":`+pid+`,"upstream_model":"m"}],
		"model_info":{"reasoning":true,"reasoning_efforts":["none","high"],"default_reasoning_effort":"high","max_output_tokens":8192,"base_model":"deepseek/deepseek-chat"}}`)
	if resp.StatusCode != 201 {
		t.Errorf("create: %d %v", resp.StatusCode, out)
	}
}

// ---- reasoning effort ----

func TestReasoningEffortToOllamaThink(t *testing.T) {
	h := newHarness(t)
	var got map[string]any
	up := showUpstream(t, thinkingShows, &got)
	ol := h.provider("ol", "ollama", up.URL)
	for m := range thinkingShows {
		h.alias(m, tgt{ol, m})
	}
	for _, c := range []struct {
		model, effort string
		want          any // nil = "think" must not be sent
	}{
		{"levels", "none", false}, {"levels", "minimal", "low"}, {"levels", "low", "low"}, {"levels", "high", "high"},
		{"levels", "xhigh", "high"}, {"levels", "max", "high"},
		{"max", "medium", "high"}, {"max", "xhigh", "max"}, {"max", "max", "max"},
		{"bool", "none", false}, {"bool", "low", true}, {"bool", "high", true}, {"bool", "xhigh", true},
		{"old", "none", false}, {"old", "medium", "medium"}, {"old", "xhigh", "high"}, {"old", "max", "high"},
		{"metaless", "max", "high"},
		{"nothink", "high", nil}, {"off", "high", nil},
	} {
		t.Run(c.model+"/"+c.effort, func(t *testing.T) {
			got = nil
			resp, b := h.mustPost("/v1/chat/completions",
				`{"model":"`+c.model+`","reasoning_effort":"`+c.effort+`","messages":[{"role":"user","content":"hi"}]}`)
			if resp.StatusCode != 200 {
				t.Fatalf("%d %s", resp.StatusCode, b)
			}
			think, sent := got["think"]
			if c.want == nil {
				if sent && think != false {
					t.Errorf("think = %v, want it omitted (Ollama answers 400 for models without thinking)", think)
				}
			} else if think != c.want {
				t.Errorf("think = %v (%T), want %v", think, think, c.want)
			}
		})
	}
}

// The model metadata is cached, and not needed at all unless thinking is on.
func TestThinkLookupIsCached(t *testing.T) {
	h := newHarness(t)
	shows := 0
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/show" {
			shows++
			io.WriteString(w, thinkingShows["levels"])
			return
		}
		writeLines(w, ollamaText("ok"), ollamaDone)
	}))
	defer up.Close()
	h.alias("local", tgt{h.provider("ol", "ollama", up.URL), "m"})
	h.mustPost("/v1/chat/completions", body(""))
	h.mustPost("/v1/chat/completions", body(`,"reasoning_effort":"none"`))
	if shows != 0 {
		t.Errorf("/api/show called %d times without thinking", shows)
	}
	for range 3 {
		h.mustPost("/v1/chat/completions", body(`,"reasoning_effort":"high"`))
	}
	if shows != 1 {
		t.Errorf("/api/show called %d times, want 1", shows)
	}
}

// ---- context overflow ----

const (
	// Ollama v0.40 (llm/llama_server.go), older Ollama runners, llama-server.
	msgOllamaNew = "the prompt is longer than the context length currently available to the model; shorten the prompt, adjust the context length in settings, or use a model with a longer context length"
	msgOllamaOld = "the input length exceeds the context length"
	msgLlamaCpp  = "request (9000 tokens) exceeds the available context size (8192 tokens), try increasing it"
)

func jsonError(msg string) string {
	b, _ := json.Marshal(map[string]any{"error": msg})
	return string(b)
}

func TestContextOverflowIsNormalized(t *testing.T) {
	status := func(code int, body string) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(code)
			io.WriteString(w, body)
		}
	}
	coded := `{"error":{"message":"Too long.","type":"invalid_request_error","code":"context_length_exceeded"}}`
	for _, c := range []struct {
		name, typ string
		up        http.HandlerFunc
		overflow  bool
		status    int
	}{
		{"code 400", "openai_compatible", status(400, coded), true, 400},
		{"code 500", "openai_compatible", status(500, coded), true, 400},
		{"llama.cpp 400", "openai_compatible", status(400, `{"error":{"code":400,"message":"`+msgLlamaCpp+`","type":"exceed_context_size_error"}}`), true, 400},
		{"llama.cpp 500", "openai_compatible", status(500, jsonError(msgLlamaCpp)), true, 400},
		{"sse error", "openai_compatible", func(w http.ResponseWriter, r *http.Request) { writeSSE(w, coded) }, true, 400},
		{"ollama new 400", "ollama", status(400, jsonError(msgOllamaNew)), true, 400},
		{"ollama old 500", "ollama", status(500, jsonError(msgOllamaOld)), true, 400},
		{"ollama ndjson error", "ollama", func(w http.ResponseWriter, r *http.Request) { writeLines(w, jsonError(msgOllamaNew)) }, true, 400},
		// Not an overflow.
		{"rate limit", "openai_compatible", status(429, jsonError("Rate limit reached: too many tokens per minute, please wait")), false, 429},
		{"output limit", "openai_compatible", status(400, jsonError("max_tokens must be less than 8192")), false, 400},
		{"crash", "ollama", status(500, jsonError("model runner has unexpectedly stopped")), false, 502},
	} {
		for _, stream := range []string{"", `,"stream":true`} {
			t.Run(c.name+stream, func(t *testing.T) {
				h := newHarness(t)
				up := httptest.NewServer(c.up)
				defer up.Close()
				h.alias("local", tgt{h.provider("p", c.typ, up.URL), "m"})
				resp, b := h.mustPost("/v1/chat/completions", body(stream))
				if resp.StatusCode != c.status {
					t.Errorf("status = %d, want %d: %s", resp.StatusCode, c.status, b)
				}
				if has := strings.Contains(b, `"code":"context_length_exceeded"`); has != c.overflow {
					t.Errorf("context_length_exceeded = %v, want %v: %s", has, c.overflow, b)
				}
			})
		}
	}
}

func TestContextOverflowAfterHeaders(t *testing.T) {
	h := newHarness(t)
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		writeLines(w, ollamaText("part"), jsonError(msgOllamaNew))
	}))
	defer up.Close()
	h.alias("local", tgt{h.provider("ol", "ollama", up.URL), "m"})
	resp, b := h.mustPost("/v1/chat/completions", body(`,"stream":true`))
	if resp.StatusCode != 200 || !strings.Contains(b, "part") || !strings.Contains(b, `"code":"context_length_exceeded"`) {
		t.Errorf("%d %s", resp.StatusCode, b)
	}
}

func TestContextOverflowDoesNotFallBack(t *testing.T) {
	h := newHarness(t)
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(500)
		io.WriteString(w, jsonError(msgOllamaOld))
	}))
	defer up.Close()
	second := false
	next := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		second = true
		writeLines(w, ollamaText("ok"), ollamaDone)
	}))
	defer next.Close()
	h.alias("local", tgt{h.provider("a", "ollama", up.URL), "m"}, tgt{h.provider("b", "ollama", next.URL), "m"})
	resp, b := h.mustPost("/v1/chat/completions", body(""))
	if second || resp.StatusCode != 400 {
		t.Errorf("fell back = %v, %d %s", second, resp.StatusCode, b)
	}
}

func TestContextOverflowOtherFormats(t *testing.T) {
	h := newHarness(t)
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		writeLines(w, jsonError(msgOllamaNew))
	}))
	defer up.Close()
	ol := h.provider("ol", "ollama", up.URL)
	h.alias("claude-sonnet-4-5", tgt{ol, "m"})
	h.alias("local", tgt{ol, "m"})
	resp, b := h.mustPost("/v1/messages", aBody(""))
	if resp.StatusCode != 400 || !strings.Contains(b, `"type":"invalid_request_error"`) || !strings.Contains(b, "context length") {
		t.Errorf("anthropic: %d %s", resp.StatusCode, b)
	}
	resp, b = h.mustPost("/api/chat", olBody(`,"stream":false`))
	if resp.StatusCode != 400 || !strings.HasPrefix(b, `{"error":"`) {
		t.Errorf("ollama: %d %s", resp.StatusCode, b)
	}
}

// ---- truncation ----

func TestOllamaTruncateFromAliasParams(t *testing.T) {
	h := newHarness(t)
	var got map[string]any
	up := showUpstream(t, thinkingShows, &got)
	h.alias("local", tgt{h.provider("ol", "ollama", up.URL), "levels"})
	h.exec(`UPDATE aliases SET params_json = '{"defaults":{"truncate":false,"shift":false}}'`)
	h.mustPost("/v1/chat/completions", body(""))
	if got["truncate"] != false || got["shift"] != false || got["options"] != nil {
		t.Errorf("converted: truncate = %v, shift = %v, options = %v", got["truncate"], got["shift"], got["options"])
	}
	// Native requests: the client's own value wins.
	h.mustPost("/api/chat", olBody(`,"truncate":true`))
	if got["truncate"] != true || got["shift"] != false || got["options"] != nil {
		t.Errorf("passthrough: truncate = %v, shift = %v, options = %v", got["truncate"], got["shift"], got["options"])
	}
}

// Other upstreams never see Ollama's fields, and embeddings keep their own
// truncate semantics.
func TestTruncateIsOllamaChatOnly(t *testing.T) {
	h := newHarness(t)
	var got map[string]any
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = nil
		json.NewDecoder(r.Body).Decode(&got)
		if r.URL.Path == "/api/embed" {
			io.WriteString(w, `{"embeddings":[[1]]}`)
			return
		}
		writeSSE(w, `{"choices":[{"index":0,"delta":{"content":"ok"},"finish_reason":"stop"}]}`, `[DONE]`)
	}))
	defer up.Close()
	h.alias("local", tgt{h.provider("oa", "openai_compatible", up.URL), "m"})
	h.alias("emb", tgt{h.provider("ol", "ollama", up.URL), "m"})
	h.exec(`UPDATE aliases SET params_json = '{"defaults":{"truncate":false,"shift":false}}'`)
	for path, b := range map[string]string{"/v1/chat/completions": body(""), "/api/chat": olBody(""),
		"/v1/embeddings": `{"model":"emb","input":"x"}`} {
		if resp, out := h.mustPost(path, b); resp.StatusCode != 200 {
			t.Fatalf("%s: %d %s", path, resp.StatusCode, out)
		}
		_, tr := got["truncate"]
		_, sh := got["shift"]
		if tr || sh || got["options"] != nil {
			t.Errorf("%s: upstream request = %v", path, got)
		}
	}
}

// ---- OpenAI-compatible upstreams ----

// With the provider adjustments off (the default) the body reaches the upstream
// as the client sent it.
func TestOpenAIPassthroughKeepsBody(t *testing.T) {
	h := newHarness(t)
	var got map[string]any
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		json.NewDecoder(r.Body).Decode(&got)
		writeSSE(w, `{"choices":[{"index":0,"delta":{"content":"ok"},"finish_reason":"stop"}]}`, `[DONE]`)
	}))
	defer up.Close()
	h.alias("local", tgt{h.provider("ds", "openai_compatible", up.URL), "deepseek-chat"})
	h.mustPost("/v1/chat/completions", `{"model":"local","max_completion_tokens":100,"tools":[{"type":"function","function":{"name":"f"}}],
		"messages":[{"role":"user","content":"a"},{"role":"assistant","content":"b"},{"role":"user","content":"c"}]}`)
	if got["max_completion_tokens"] != 100.0 || got["max_tokens"] != nil {
		t.Errorf("max tokens fields: %v / %v", got["max_completion_tokens"], got["max_tokens"])
	}
	if _, ok := got["messages"].([]any)[1].(map[string]any)["reasoning_content"]; ok {
		t.Errorf("messages = %v", got["messages"])
	}
}

func TestOpenAIPassthroughAdjustments(t *testing.T) {
	h := newHarness(t)
	var got map[string]any
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = nil
		json.NewDecoder(r.Body).Decode(&got)
		writeSSE(w, `{"choices":[{"index":0,"delta":{"content":"ok"},"finish_reason":"stop"}]}`, `[DONE]`)
	}))
	defer up.Close()
	h.alias("local", tgt{h.provider("ds", "openai_compatible", up.URL), "deepseek-chat"})
	h.exec(`UPDATE providers SET use_max_tokens = 1, fill_reasoning_content = 1`)
	send := func(extra string) {
		t.Helper()
		resp, b := h.mustPost("/v1/chat/completions", `{"model":"local"`+extra+`,"x_custom":1,"messages":[{"role":"user","content":"a"},
			{"role":"assistant","content":"b"},{"role":"user","content":"c"},
			{"role":"assistant","content":null,"reasoning_content":"why","tool_calls":[]}]}`)
		if resp.StatusCode != 200 {
			t.Fatalf("%d %s", resp.StatusCode, b)
		}
		if _, ok := got["max_completion_tokens"]; ok || got["x_custom"] != 1.0 {
			t.Errorf("%s: body = %v", extra, got)
		}
	}
	for extra, want := range map[string]any{
		`,"max_completion_tokens":100`:                   100.0,
		`,"max_completion_tokens":100,"max_tokens":900`:  100.0,
		`,"max_completion_tokens":null,"max_tokens":900`: 900.0,
		`,"max_tokens":900`:                              900.0,
		``:                                               nil,
	} {
		if send(extra); got["max_tokens"] != want {
			t.Errorf("%s: max_tokens = %v, want %v", extra, got["max_tokens"], want)
		}
	}
	msgs := got["messages"].([]any)
	for i, want := range []any{nil, "", nil, "why"} {
		if v := msgs[i].(map[string]any)["reasoning_content"]; v != want {
			t.Errorf("messages[%d].reasoning_content = %v, want %v", i, v, want)
		}
	}
	h.exec(`UPDATE aliases SET params_json = '{"overrides":{"max_tokens":50}}'`)
	if send(`,"max_completion_tokens":100`); got["max_tokens"] != 50.0 {
		t.Errorf("alias limit: max_tokens = %v", got["max_tokens"])
	}
}

func TestAdminProviderAdjustments(t *testing.T) {
	_, a := newAdminHarness(t, nil)
	a.login(adminPassword)
	_, out := a.do("POST", "/admin/api/providers", `{"name":"p","type":"openai_compatible","base_url":"http://127.0.0.1:1","use_max_tokens":true}`)
	p := out["provider"].(map[string]any)
	if p["use_max_tokens"] != true || p["fill_reasoning_content"] != false || p["prompt_progress"] != false {
		t.Errorf("created = %v", p)
	}
	path := "/admin/api/providers/" + itoa(int64(p["id"].(float64)))
	a.do("PATCH", path, `{"use_max_tokens":false,"fill_reasoning_content":true,"prompt_progress":true}`)
	if _, p = a.do("GET", path, ""); p["use_max_tokens"] != false || p["fill_reasoning_content"] != true || p["prompt_progress"] != true {
		t.Errorf("updated = %v", p)
	}
}

// Without num_ctx the trained maximum is reported although Ollama may run the
// model with less; the admin UI points that out.
func TestGuessedContextLength(t *testing.T) {
	const model = `"capabilities":["completion"],"model_info":{"general.architecture":"q","q.context_length":262144}`
	up := showUpstream(t, map[string]string{
		"m":          `{` + model + `}`,
		"modelfile":  `{"parameters":"num_ctx 8192",` + model + `}`,
		"serving":    `{"serving_context_length":262144,` + model + `}`,
		"serves8k":   `{"serving_context_length":8192,` + model + `}`,
		"embeddings": `{"capabilities":["embedding"],"model_info":{"general.architecture":"q","q.context_length":2048}}`,
	}, nil)
	h, a := newAdminHarness(t, nil)
	a.login(adminPassword)
	h.key = h.newKey(&store.VirtualKey{Name: "k"})
	ol := h.provider("ol", "ollama", up.URL)
	guessed := h.alias("guessed", tgt{ol, "m"})
	serves8k := h.alias("serves8k", tgt{ol, "serves8k"})
	h.alias("modelfile", tgt{ol, "modelfile"})
	h.alias("serving", tgt{ol, "serving"})
	h.alias("embeddings", tgt{ol, "embeddings"})
	h.exec(`UPDATE aliases SET params_json = '{"overrides":{"num_ctx":4096}}' WHERE id = ?`, h.alias("param", tgt{ol, "m"}))
	h.exec(`UPDATE aliases SET model_info_json = '{"context_length":4096}' WHERE id = ?`, h.alias("manual", tgt{ol, "m"}))

	_, out := a.do("GET", "/admin/api/aliases/guessed-contexts", "")
	want := map[string]any{itoa(guessed): 262144.0, itoa(serves8k): 262144.0}
	if !reflect.DeepEqual(out["data"], want) {
		t.Errorf("guessed = %v, want %v", out, want)
	}
	got, _ := liteLLMInfo(t, h)
	if n := got["guessed"]["model_info"].(map[string]any)["max_input_tokens"]; n != 262144.0 {
		t.Errorf("max_input_tokens = %v", n)
	}
}

// Earlier thinking survives the conversion from the other formats.
func TestReasoningReachesOpenAIUpstream(t *testing.T) {
	h := newHarness(t)
	var got map[string]any
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		json.NewDecoder(r.Body).Decode(&got)
		writeSSE(w, `{"choices":[{"index":0,"delta":{"content":"ok"},"finish_reason":"stop"}]}`, `[DONE]`)
	}))
	defer up.Close()
	p := h.provider("ds", "openai_compatible", up.URL)
	h.alias("claude-sonnet-4-5", tgt{p, "deepseek-chat"})
	h.alias("local", tgt{p, "deepseek-chat"})
	check := func(name string) {
		t.Helper()
		m := got["messages"].([]any)[1].(map[string]any)
		if m["reasoning_content"] != "because" {
			t.Errorf("%s: assistant message = %v", name, m)
		}
	}
	h.mustPost("/v1/messages", `{"model":"claude-sonnet-4-5","max_tokens":10,"thinking":{"type":"enabled","budget_tokens":1024},"messages":[
		{"role":"user","content":"a"},
		{"role":"assistant","content":[{"type":"thinking","thinking":"because","signature":""},{"type":"text","text":"b"}]},
		{"role":"user","content":"c"}]}`)
	check("anthropic")
	h.mustPost("/api/chat", `{"model":"local","messages":[{"role":"user","content":"a"},
		{"role":"assistant","content":"b","thinking":"because"},{"role":"user","content":"c"}]}`)
	check("ollama")
	// With fill_reasoning_content, turns without thinking get an empty field.
	h.exec(`UPDATE providers SET fill_reasoning_content = 1`)
	h.mustPost("/api/chat", `{"model":"local","messages":[{"role":"user","content":"a"},{"role":"assistant","content":"b"},{"role":"user","content":"c"}]}`)
	for i, want := range []any{nil, "", nil} {
		if v := got["messages"].([]any)[i].(map[string]any)["reasoning_content"]; v != want {
			t.Errorf("filled: messages[%d].reasoning_content = %v, want %v", i, v, want)
		}
	}
}

// ---- incomplete streams and retries ----

func TestTimeoutTellsClientNotToRetry(t *testing.T) {
	for _, c := range []struct {
		setting string
		lines   []string
	}{
		{"ttft_timeout_ms", nil},
		{"idle_timeout_ms", []string{ollamaText("part")}},
		{"max_duration_ms", nil},
	} {
		t.Run(c.setting, func(t *testing.T) {
			h := newHarness(t)
			up, _, _ := blockingUpstream(c.lines...)
			defer up.Close()
			h.alias("local", tgt{h.provider("ol", "ollama", up.URL), "m"})
			h.onlyTimeouts(map[string]any{c.setting: 20_000})
			ch := h.postAsync(context.Background(), "/v1/chat/completions", body(""))
			h.waitTimers(1)
			h.clock.Advance(20 * time.Second)
			resp := waitResp(t, ch)
			defer resp.Body.Close()
			if resp.StatusCode != 504 || resp.Header.Get("x-should-retry") != "false" {
				t.Errorf("%d x-should-retry = %q", resp.StatusCode, resp.Header.Get("x-should-retry"))
			}
		})
	}
}

func TestDoneWithoutFinishReasonIsAnError(t *testing.T) {
	h := newHarness(t)
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		writeSSE(w, `{"choices":[{"index":0,"delta":{"content":"par"}}]}`, `[DONE]`)
	}))
	defer up.Close()
	h.alias("local", tgt{h.provider("p", "openai_compatible", up.URL), "m"})
	if resp, b := h.mustPost("/v1/chat/completions", body(`,"stream":true`)); !strings.Contains(b, `"error"`) || strings.Contains(b, "[DONE]") {
		t.Errorf("stream: %d %s", resp.StatusCode, b)
	}
	if resp, b := h.mustPost("/v1/chat/completions", body("")); resp.StatusCode != 502 {
		t.Errorf("non-stream: %d %s", resp.StatusCode, b)
	}
}

func TestUpstreamRetryAfterIsForwarded(t *testing.T) {
	for _, code := range []int{429, 503} {
		h := newHarness(t)
		up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Retry-After", "7")
			w.WriteHeader(code)
			io.WriteString(w, jsonError("slow down"))
		}))
		defer up.Close()
		h.alias("local", tgt{h.provider("p", "openai_compatible", up.URL), "m"})
		resp, _ := h.mustPost("/v1/chat/completions", body(""))
		if resp.Header.Get("Retry-After") != "7" {
			t.Errorf("upstream %d: client got %d, Retry-After = %q", code, resp.StatusCode, resp.Header.Get("Retry-After"))
		}
	}
}

// The session ID is recorded and can be filtered on, but stays in the gateway.
func TestSessionIDIsLoggedNotForwarded(t *testing.T) {
	h, a := logHarness(t)
	var forwarded []string
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost && r.URL.Path != "/api/show" {
			for k, v := range r.Header {
				if strings.Contains(strings.ToLower(k), "session") {
					forwarded = append(forwarded, k+"="+v[0])
				}
			}
		}
		switch r.URL.Path {
		case "/api/chat":
			writeLines(w, ollamaText("ok"), ollamaDone)
		case "/v1/chat/completions":
			w.Header().Set("Content-Type", "text/event-stream")
			io.WriteString(w, `data: {"choices":[{"index":0,"delta":{"content":"ok"},"finish_reason":"stop"}]}`+"\n\ndata: [DONE]\n\n")
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer up.Close()
	h.alias("ol", tgt{h.provider("ol", "ollama", up.URL), "m"})
	h.alias("oa", tgt{h.provider("oa", "openai_compatible", up.URL), "m"})
	h.key = h.newKey(&store.VirtualKey{Name: "k", LogMode: store.LogFull})

	post := func(path, model, session string) {
		t.Helper()
		req, _ := http.NewRequest("POST", h.gw.URL+path, strings.NewReader(
			`{"model":"`+model+`","max_tokens":9,"stream":false,"messages":[{"role":"user","content":"hi"}]}`))
		req.Header.Set("Authorization", "Bearer "+h.key)
		req.Header.Set("Content-Type", "application/json")
		if session != "" {
			req.Header.Set("x-opencode-session", session)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		if b, _ := io.ReadAll(resp.Body); resp.StatusCode != 200 {
			t.Fatalf("%s: %d %s", path, resp.StatusCode, b)
		}
	}
	long := strings.Repeat("x", 300)
	post("/v1/chat/completions", "oa", "ses_1") // passthrough
	post("/v1/chat/completions", "ol", "ses_1")
	post("/v1/messages", "ol", "ses_1")
	post("/api/chat", "ol", "ses_1")
	post("/v1/chat/completions", "oa", "ses_2")
	post("/v1/chat/completions", "oa", long)
	post("/v1/chat/completions", "oa", "")
	waitLogs(t, a, 7)
	for session, want := range map[string]int{"ses_1": 4, "ses_2": 1, "ses_": 0, long[:128]: 1} {
		_, out := a.do("GET", "/admin/api/logs?session_id="+session, "")
		data := out["data"].([]any)
		if len(data) != want {
			t.Errorf("session %.10s: %d rows, want %d", session, len(data), want)
		}
		for _, d := range data {
			if got := d.(map[string]any)["session_id"]; got != session {
				t.Errorf("session_id = %v, want %s", got, session)
			}
		}
	}
	if len(forwarded) > 0 {
		t.Errorf("forwarded upstream: %v", forwarded)
	}
}
