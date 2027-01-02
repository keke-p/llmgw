package server

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"llmgw/internal/gateway"
	"llmgw/internal/store"
)

// waitLive polls until the requests in progress satisfy cond.
func (h *harness) waitLive(what string, cond func([]gateway.LiveRequest) bool) []gateway.LiveRequest {
	h.t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		l := h.srv.engine.Live.Snapshot(h.srv.engine.Clock.Now())
		if cond(l) {
			return l
		}
		if time.Now().After(deadline) {
			b, _ := json.MarshalIndent(l, "", " ")
			h.t.Fatalf("%s: not reached: %s", what, b)
		}
		time.Sleep(2 * time.Millisecond)
	}
}

func liveChat(prompt string) string {
	return `{"model":"m","stream":true,"messages":[{"role":"user","content":"` + prompt + `"}]}`
}

func TestLiveRunningAndQueued(t *testing.T) {
	h := newHarness(t)
	up, received, _ := blockingUpstream(ollamaText("hel"), ollamaText("lo"))
	defer up.Close()
	pid := h.provider("gpu", "ollama", up.URL)
	h.exec(`UPDATE providers SET max_concurrency = 1 WHERE id = ?`, pid)
	h.alias("m", tgt{pid, "x"})
	h.onlyTimeouts(map[string]any{"queue_timeout_ms": 60_000, "idle_timeout_ms": 120_000, "max_duration_ms": 1_800_000})

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	h.postAsync(ctx, "/v1/chat/completions", liveChat("first"))
	<-received
	h.waitLive("generating", func(l []gateway.LiveRequest) bool { return len(l) == 1 && l[0].Tokens == 2 })
	h.postAsync(ctx, "/v1/chat/completions", liveChat("second"))
	h.waitLive("one queued", func(l []gateway.LiveRequest) bool { return len(l) == 2 && l[1].QueuePosition == 1 })
	h.postAsync(ctx, "/v1/chat/completions", liveChat("third"))
	h.waitLive("two queued", func(l []gateway.LiveRequest) bool { return len(l) == 3 && l[2].QueuePosition == 2 })
	h.waitTimers(4) // idle and max_duration of the first, queue of the others
	h.clock.Advance(10 * time.Second)

	l := h.srv.engine.Live.Snapshot(h.clock.Now())
	if r := l[0]; r.Phase != gateway.LiveGenerating || r.Prompt != "first" || r.Output != "hello" || r.OutputKind != "content" ||
		r.ProviderName != "gpu" || r.UpstreamModel != "x" || r.KeyName != "test" || r.Alias != "m" ||
		r.SilentMS != 10_000 || r.TimeoutMS != 120_000 ||
		r.RunMS != 10_000 || r.MaxDurationMS != 1_800_000 || r.QueuePosition != 0 {
		t.Errorf("running = %+v", r)
	}
	for i, want := range []string{"second", "third"} {
		if r := l[i+1]; r.Phase != gateway.LiveQueueProvider || r.Prompt != want || r.ProviderName != "gpu" ||
			r.PhaseMS != 10_000 || r.RunMS != 0 || r.MaxDurationMS != 0 || r.TimeoutMS != 60_000 {
			t.Errorf("queued = %+v", r)
		}
	}
	cancel()
	h.waitLive("empty", func(l []gateway.LiveRequest) bool { return len(l) == 0 })
}

func TestLiveKeyQueueAndHiddenBodies(t *testing.T) {
	h := newHarness(t)
	up, received, _ := blockingUpstream(ollamaText("secret answer"))
	defer up.Close()
	h.alias("m", tgt{h.provider("gpu", "ollama", up.URL), "x"})
	h.onlyTimeouts(map[string]any{"queue_timeout_ms": 0})
	for _, mode := range []string{store.LogMetadataOnly, store.LogNone} {
		h.key = h.newKey(&store.VirtualKey{Name: mode, LogMode: mode, MaxConcurrency: 1})
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	h.postAsync(ctx, "/v1/chat/completions", liveChat("secret"))
	<-received
	h.waitLive("generating", func(l []gateway.LiveRequest) bool { return len(l) == 1 && l[0].Tokens == 1 })
	h.postAsync(ctx, "/v1/chat/completions", liveChat("secret"))
	l := h.waitLive("queued", func(l []gateway.LiveRequest) bool { return len(l) == 2 && l[1].Phase == gateway.LiveQueueKey })
	if l[1].QueuePosition != 1 || l[1].ProviderID != 0 {
		t.Errorf("queued = %+v", l[1])
	}
	d, ok := h.srv.engine.Live.Detail(l[0].ID, h.clock.Now())
	b, _ := json.Marshal([]any{l, d})
	if !ok || !d.BodyHidden || strings.Contains(string(b), "secret") {
		t.Errorf("bodies must be hidden: %s", b)
	}
	if body, ok := h.srv.engine.Live.RequestBody(l[0].ID); !ok || body != nil {
		t.Errorf("request body = %q, %v", body, ok)
	}
}

func TestLiveWithheldToolCall(t *testing.T) {
	h := newHarness(t)
	u := newToolUpstream(t)
	h.alias("m", tgt{h.provider("ol", "ollama", u.URL), "parsed"})
	h.onlyTimeouts(map[string]any{"idle_timeout_ms": 120_000})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	h.postAsync(ctx, "/v1/chat/completions", `{"model":"m","messages":[{"role":"user","content":"write it"}]`+toolsField+`}`)
	u.send(t, ollamaProgress)
	u.send(t, ollamaProgress)
	h.waitLive("withheld", func(l []gateway.LiveRequest) bool {
		return len(l) == 1 && l[0].Phase == gateway.LiveGenerating && l[0].Undelivered == 2 && l[0].OutputKind == ""
	})
	u.send(t, ollamaWrite)
	l := h.waitLive("delivered", func(l []gateway.LiveRequest) bool { return len(l) == 1 && l[0].OutputKind == "tool_call" })
	if l[0].Tokens != 3 || l[0].Undelivered != 0 || l[0].Output != `write {"filePath":"a.html"}` {
		t.Errorf("live = %+v", l[0])
	}
}

func TestLivePromptProgress(t *testing.T) {
	h, up, _ := promptHarness(t, true, map[string]any{"ttft_timeout_ms": 300_000, "idle_timeout_ms": 120_000})
	h.postAsync(context.Background(), "/v1/chat/completions", body(`,"stream":true`))
	h.waitTimers(1)
	l := h.waitLive("waiting", func(l []gateway.LiveRequest) bool { return len(l) == 1 && l[0].Phase == gateway.LiveWaiting })
	if l[0].TimeoutMS != 300_000 {
		t.Errorf("waiting = %+v", l[0])
	}
	up.send(t, llamaProgress(1000))
	l = h.waitLive("prompt", func(l []gateway.LiveRequest) bool { return l[0].Phase == gateway.LivePrompt })
	if p := l[0].PromptProgress; p == nil || p.Processed != 1000 || p.Total != 50000 || l[0].TimeoutMS != 120_000 {
		t.Errorf("prompt = %+v", l[0])
	}
	up.send(t, llamaText)
	h.waitLive("generating", func(l []gateway.LiveRequest) bool { return l[0].Phase == gateway.LiveGenerating })
	up.send(t, llamaStop)
	up.send(t, "[DONE]")
	h.waitLive("empty", func(l []gateway.LiveRequest) bool { return len(l) == 0 })
}

func TestLiveFallbackAndEmbeddings(t *testing.T) {
	h := newHarness(t)
	bad := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(500) }))
	defer bad.Close()
	up, received, _ := blockingUpstream()
	defer up.Close()
	h.alias("m", tgt{h.provider("bad", "ollama", bad.URL), "x"}, tgt{h.provider("good", "ollama", up.URL), "y"})
	h.onlyTimeouts(nil)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	h.postAsync(ctx, "/v1/embeddings", `{"model":"m","input":["some text","b"]}`)
	<-received
	l := h.waitLive("second target", func(l []gateway.LiveRequest) bool { return len(l) == 1 && l[0].Phase == gateway.LiveWaiting })
	if r := l[0]; r.ProviderName != "good" || r.UpstreamModel != "y" || r.Target != 2 || r.Prompt != "some text" || r.MessageCount != 2 {
		t.Errorf("live = %+v", r)
	}
}

func TestLiveAdminAPI(t *testing.T) {
	h, a := newAdminHarness(t, nil)
	if resp, _ := a.do("GET", "/admin/api/live", ""); resp.StatusCode != http.StatusUnauthorized {
		t.Errorf("without login: %d", resp.StatusCode)
	}
	a.login(adminPassword)
	up, received, _ := blockingUpstream(ollamaText("out"))
	defer up.Close()
	pid := h.provider("gpu", "ollama", up.URL)
	h.exec(`UPDATE providers SET max_concurrency = 1 WHERE id = ?`, pid)
	h.alias("m", tgt{pid, "x"})
	h.key = h.newKey(&store.VirtualKey{Name: "k"})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	h.postAsync(ctx, "/v1/chat/completions", liveChat("one"))
	<-received
	h.waitLive("generating", func(l []gateway.LiveRequest) bool { return len(l) == 1 && l[0].Tokens == 1 })
	h.postAsync(ctx, "/v1/chat/completions", liveChat("two"))
	l := h.waitLive("queued", func(l []gateway.LiveRequest) bool { return len(l) == 2 && l[1].QueuePosition == 1 })

	_, got := a.do("GET", "/admin/api/live", "")
	p := got["providers"].([]any)[0].(map[string]any)
	if p["name"] != "gpu" || p["active"] != 1.0 || p["queued"] != 1.0 || p["max_concurrency"] != 1.0 || len(got["requests"].([]any)) != 2 {
		t.Errorf("live = %v", got)
	}
	path := "/admin/api/live/" + itoa(l[0].ID)
	if _, d := a.do("GET", path, ""); d["content"] != "out" || d["phase"] != "generating" {
		t.Errorf("detail = %v", d)
	}
	_, d := a.do("GET", path+"/request", "")
	if b, _ := json.Marshal(d["request_body"]); !strings.Contains(string(b), `"one"`) {
		t.Errorf("request = %v", d)
	}
	cancel()
	h.waitLive("empty", func(l []gateway.LiveRequest) bool { return len(l) == 0 })
	for _, suffix := range []string{"", "/request"} {
		if resp, _ := a.do("GET", path+suffix, ""); resp.StatusCode != http.StatusNotFound {
			t.Errorf("finished request%s: %d", suffix, resp.StatusCode)
		}
	}
}
