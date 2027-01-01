package server

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

const (
	llamaText = `{"choices":[{"index":0,"delta":{"content":"hello"}}]}`
	llamaStop = `{"choices":[{"index":0,"delta":{},"finish_reason":"stop"}]}`
)

func llamaProgress(processed int) string {
	return fmt.Sprintf(`{"choices":[{"index":0,"finish_reason":null,"delta":{"role":"assistant","content":null}}],"prompt_progress":{"total":50000,"cache":0,"processed":%d,"time_ms":5}}`, processed)
}

// promptHarness runs the gateway against a llama.cpp mock that sends the SSE
// payloads written to the returned toolUpstream.
func promptHarness(t *testing.T, enabled bool, timeouts map[string]any) (*harness, *toolUpstream, logLines) {
	h := newHarness(t)
	logs := make(logLines, 64)
	h.srv.engine.Log = slog.New(slog.NewTextHandler(logs, nil))
	u := &toolUpstream{lines: make(chan string)}
	u.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var q map[string]any
		_ = json.NewDecoder(r.Body).Decode(&q)
		u.mu.Lock()
		u.got = q
		u.mu.Unlock()
		for {
			select {
			case l := <-u.lines:
				writeSSE(w, l)
				if l == "[DONE]" {
					return
				}
			case <-r.Context().Done():
				return
			case <-time.After(10 * time.Second): // safety net
				return
			}
		}
	}))
	t.Cleanup(u.Close)
	h.alias("local", tgt{h.provider("lc", "openai_compatible", u.URL), "m"})
	if enabled {
		h.exec(`UPDATE providers SET prompt_progress = 1`)
	}
	h.onlyTimeouts(timeouts)
	return h, u, logs
}

func (u *toolUpstream) field(k string) any {
	u.mu.Lock()
	defer u.mu.Unlock()
	return u.got[k]
}

func TestPromptProgressOutlastsTTFT(t *testing.T) {
	for name, c := range map[string]struct{ path, body string }{
		"passthrough": {"/v1/chat/completions", body(`,"stream":true`)},
		"non_stream":  {"/v1/chat/completions", body("")},
		"converted":   {"/api/chat", `{"model":"local","messages":[{"role":"user","content":"hi"}]}`},
	} {
		t.Run(name, func(t *testing.T) {
			h, up, logs := promptHarness(t, true, map[string]any{"ttft_timeout_ms": 300_000, "idle_timeout_ms": 120_000})
			ch := h.postAsync(context.Background(), c.path, c.body)
			h.waitTimers(1) // TTFT
			up.send(t, llamaProgress(0))
			up.send(t, llamaProgress(1000))
			up.send(t, llamaProgress(1000)) // read only after the one before was handled or queued
			for i := 2; i <= 20; i++ {
				if i == 2 {
					// The first advance has no log line; wait until it swapped the timers.
					h.waitIdleOnly()
				}
				h.clock.Advance(100 * time.Second)
				up.send(t, llamaProgress(1000*i))
				if l := logs.next(t); i == 20 {
					for _, want := range []string{"level=INFO", "alias=local", "upstream_model=m", "prompt_tokens_processed=20000", "prompt_tokens_total=50000", "tok_per_s=10"} {
						if !strings.Contains(l, want) {
							t.Errorf("log %q lacks %q", l, want)
						}
					}
				}
			}
			for _, l := range []string{llamaText, llamaStop, "[DONE]"} {
				up.send(t, l)
			}
			resp := waitResp(t, ch)
			b, _ := io.ReadAll(resp.Body)
			if out := string(b); resp.StatusCode != 200 || !strings.Contains(out, "hello") || strings.Contains(out, "prompt_progress") {
				t.Errorf("%d %s", resp.StatusCode, out)
			}
			if up.field("return_progress") != true {
				t.Error("return_progress must be requested")
			}
		})
	}
}

// waitIdleOnly waits until the TTFT timer (300s) was replaced by the idle
// timer (120s). Both count as one armed timer, so look at the due time.
func (h *harness) waitIdleOnly() {
	h.t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if d, ok := h.clock.Next(); ok && d == 120*time.Second && h.clock.Active() == 1 {
			return
		}
		time.Sleep(2 * time.Millisecond)
	}
	h.t.Fatal("the idle timer did not replace the TTFT timer")
}

func TestPromptProgressStalls(t *testing.T) {
	h, up, logs := promptHarness(t, true, map[string]any{"ttft_timeout_ms": 300_000, "idle_timeout_ms": 120_000})
	ch := h.postAsync(context.Background(), "/v1/chat/completions", body(""))
	h.waitTimers(1)
	up.send(t, llamaProgress(1000))
	h.waitIdleOnly()
	h.clock.Advance(100 * time.Second)
	up.send(t, llamaProgress(1000)) // no advance: must not reset the timer
	time.Sleep(50 * time.Millisecond)
	h.clock.Advance(20*time.Second - time.Millisecond)
	select {
	case <-ch:
		t.Fatal("timed out early")
	case <-time.After(20 * time.Millisecond):
	}
	h.clock.Advance(time.Millisecond)
	resp := waitResp(t, ch)
	b, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != 504 || !strings.Contains(string(b), "timeout: idle exceeded 120s") {
		t.Errorf("%d %s", resp.StatusCode, b)
	}
	l := logs.next(t)
	for _, want := range []string{"level=WARN", "prompt_tokens_processed=1000", "since_last_receive_s=120", "idle exceeded 120s"} {
		if !strings.Contains(l, want) {
			t.Errorf("log %q lacks %q", l, want)
		}
	}
}

func TestPromptProgressOptions(t *testing.T) {
	for name, c := range map[string]struct {
		enabled bool
		extra   string
		sent    any
		forward bool
	}{
		"off":                     {false, "", nil, true}, // nothing is asked for or removed
		"on":                      {true, "", true, false},
		"on, client asks":         {true, `,"return_progress":true`, true, true},
		"on, client says false":   {true, `,"return_progress":false`, true, false},
		"off, client asks itself": {false, `,"return_progress":true`, true, true},
	} {
		t.Run(name, func(t *testing.T) {
			h, up, _ := promptHarness(t, c.enabled, nil)
			ch := h.postAsync(context.Background(), "/v1/chat/completions", body(`,"stream":true`+c.extra))
			for _, l := range []string{llamaProgress(0), llamaProgress(10), llamaText, llamaStop, "[DONE]"} {
				up.send(t, l)
			}
			resp := waitResp(t, ch)
			b, _ := io.ReadAll(resp.Body)
			if got := strings.Contains(string(b), "prompt_progress"); got != c.forward {
				t.Errorf("forwarded = %v: %s", got, b)
			}
			if got := up.field("return_progress"); got != c.sent {
				t.Errorf("return_progress = %v, want %v", got, c.sent)
			}
		})
	}
}

// With the setting off, or without any advance, TTFT still applies.
func TestPromptProgressKeepsTTFT(t *testing.T) {
	for _, enabled := range []bool{true, false} {
		h, up, _ := promptHarness(t, enabled, map[string]any{"ttft_timeout_ms": 300_000, "idle_timeout_ms": 120_000})
		ch := h.postAsync(context.Background(), "/v1/chat/completions", body(""))
		h.waitTimers(1)
		up.send(t, llamaProgress(0))
		if !enabled {
			up.send(t, llamaProgress(1000))
		}
		time.Sleep(50 * time.Millisecond)
		h.clock.Advance(300 * time.Second)
		resp := waitResp(t, ch)
		b, _ := io.ReadAll(resp.Body)
		if !strings.Contains(string(b), "timeout: ttft exceeded 300s") {
			t.Errorf("enabled=%v: %s", enabled, b)
		}
	}
}
