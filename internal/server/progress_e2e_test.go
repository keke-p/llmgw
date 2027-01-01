package server

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

const (
	toolsField     = `,"tools":[{"type":"function","function":{"name":"write","parameters":{"type":"object"}}}]`
	ollamaProgress = `{"model":"m","message":{"role":"assistant","content":""},"done":false,"logprobs":[{"token":"a","logprob":-0.1}]}`
	ollamaWrite    = `{"model":"m","message":{"role":"assistant","content":"","tool_calls":[{"function":{"name":"write","arguments":{"filePath":"a.html"}}}]},"done":false,"logprobs":[{"token":"b","logprob":-0.1}]}`
)

// toolUpstream is an Ollama mock that sends the lines written to the channel.
// Closing the channel ends the response. Its model "parsed" has a parser.
type toolUpstream struct {
	*httptest.Server
	lines chan string
	mu    sync.Mutex
	got   map[string]any // last /api/chat body
}

func newToolUpstream(t *testing.T) *toolUpstream {
	u := &toolUpstream{lines: make(chan string)}
	u.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var q map[string]any
		_ = json.NewDecoder(r.Body).Decode(&q)
		if r.URL.Path == "/api/show" {
			if q["model"] == "parsed" {
				io.WriteString(w, `{"capabilities":["completion","tools"],"parser":"qwen4"}`)
			} else {
				io.WriteString(w, `{"capabilities":["completion","tools"]}`)
			}
			return
		}
		u.mu.Lock()
		u.got = q
		u.mu.Unlock()
		for {
			select {
			case l, ok := <-u.lines:
				if !ok {
					return
				}
				writeLines(w, l)
			case <-r.Context().Done():
				return
			case <-time.After(10 * time.Second): // safety net
				return
			}
		}
	}))
	t.Cleanup(u.Close)
	return u
}

func (u *toolUpstream) send(t *testing.T, line string) {
	t.Helper()
	select {
	case u.lines <- line:
	case <-time.After(5 * time.Second):
		t.Fatal("upstream is not reading")
	}
}

func (u *toolUpstream) logprobs() any {
	u.mu.Lock()
	defer u.mu.Unlock()
	return u.got["logprobs"]
}

// logLines is a slog handler target that hands out the lines of one message.
type logLines chan string

func (l logLines) Write(b []byte) (int, error) {
	if strings.Contains(string(b), "undelivered_tokens") {
		l <- string(b)
	}
	return len(b), nil
}

func (l logLines) next(t *testing.T) string {
	t.Helper()
	select {
	case s := <-l:
		return s
	case <-time.After(5 * time.Second):
		t.Fatal("no progress log")
		return ""
	}
}

func progressHarness(t *testing.T, timeouts map[string]any) (*harness, *toolUpstream, logLines) {
	h := newHarness(t)
	logs := make(logLines, 64)
	h.srv.engine.Log = slog.New(slog.NewTextHandler(logs, nil))
	up := newToolUpstream(t)
	h.alias("local", tgt{h.provider("ol", "ollama", up.URL), "parsed"})
	h.onlyTimeouts(timeouts)
	return h, up, logs
}

func TestToolCallProgressKeepsIdleTimerAlive(t *testing.T) {
	for _, stream := range []bool{true, false} {
		t.Run(map[bool]string{true: "stream", false: "non_stream"}[stream], func(t *testing.T) {
			h, up, logs := progressHarness(t, map[string]any{"idle_timeout_ms": 120_000})
			extra := toolsField
			if stream {
				extra += `,"stream":true`
			}
			ch := h.postAsync(context.Background(), "/v1/chat/completions", body(extra))
			up.send(t, ollamaProgress)
			h.waitTimers(1) // idle armed by the first progress chunk
			for i := 1; i <= 20; i++ {
				h.clock.Advance(100 * time.Second)
				up.send(t, ollamaProgress)
				// The log line is written after the idle timer was reset.
				l := logs.next(t)
				if i == 20 {
					for _, want := range []string{"level=INFO", "alias=local", "upstream_model=parsed", "undelivered_tokens=21", "tok_per_s=0"} {
						if !strings.Contains(l, want) {
							t.Errorf("log %q lacks %q", l, want)
						}
					}
				}
			}
			up.send(t, ollamaWrite)
			up.send(t, ollamaDone)
			resp := waitResp(t, ch)
			b, _ := io.ReadAll(resp.Body)
			out := string(b)
			if resp.StatusCode != 200 || !strings.Contains(out, `"name":"write"`) || !strings.Contains(out, `a.html`) || strings.Contains(out, "error") {
				t.Errorf("%d %s", resp.StatusCode, out)
			}
			if stream {
				// role/tool call, finish, [DONE]: progress chunks are not forwarded.
				if n := strings.Count(out, "data: "); n > 4 {
					t.Errorf("progress was forwarded (%d events): %s", n, out)
				}
			}
			if up.logprobs() != true {
				t.Error("logprobs must be requested")
			}
			if rec := h.record(); rec.TimeoutPhase != "" || rec.Error != "" {
				t.Errorf("record = %+v", rec)
			}
		})
	}
}

func TestToolCallProgressStops(t *testing.T) {
	h, up, logs := progressHarness(t, map[string]any{"idle_timeout_ms": 120_000})
	ch := h.postAsync(context.Background(), "/v1/chat/completions", body(toolsField))
	up.send(t, ollamaProgress)
	h.waitTimers(1)
	h.clock.Advance(100 * time.Second)
	up.send(t, ollamaProgress)
	logs.next(t)

	h.clock.Advance(120*time.Second - time.Millisecond)
	select {
	case <-ch:
		t.Fatal("timed out before 120s")
	case <-time.After(20 * time.Millisecond):
	}
	h.clock.Advance(time.Millisecond)
	resp := waitResp(t, ch)
	b, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != 504 || !strings.Contains(string(b), "timeout: idle exceeded 120s") {
		t.Errorf("%d %s", resp.StatusCode, b)
	}
	l := logs.next(t)
	for _, want := range []string{"level=WARN", "alias=local", "upstream_model=parsed", "undelivered_tokens=2", "since_last_receive_s=120", "timeout: idle exceeded 120s"} {
		if !strings.Contains(l, want) {
			t.Errorf("log %q lacks %q", l, want)
		}
	}
}

func TestToolCallProgressDisarmsTTFT(t *testing.T) {
	h, up, _ := progressHarness(t, map[string]any{"ttft_timeout_ms": 300_000})
	ch := h.postAsync(context.Background(), "/v1/chat/completions", body(toolsField))
	h.waitTimers(1) // TTFT armed
	up.send(t, ollamaProgress)
	h.waitTimers(0)
	h.clock.Advance(1000 * time.Second)
	up.send(t, ollamaWrite)
	up.send(t, ollamaDone)
	resp := waitResp(t, ch)
	b, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != 200 || !strings.Contains(string(b), `"name":"write"`) {
		t.Errorf("%d %s", resp.StatusCode, b)
	}
}

func TestLogprobsOnlyWhereSupported(t *testing.T) {
	native := `{"model":"%m","messages":[{"role":"user","content":"hi"}],"stream":false` + toolsField + `}`
	for name, c := range map[string]struct {
		model, path, body string
		want              any
	}{
		"tools, parser":      {"parsed", "/v1/chat/completions", body(toolsField), true},
		"tools, no parser":   {"plain", "/v1/chat/completions", body(toolsField), nil},
		"no tools, parser":   {"parsed", "/v1/chat/completions", body(""), nil},
		"ollama passthrough": {"parsed", "/api/chat", strings.Replace(native, "%m", "local", 1), nil},
	} {
		t.Run(name, func(t *testing.T) {
			h := newHarness(t)
			up := newToolUpstream(t)
			h.alias("local", tgt{h.provider("ol", "ollama", up.URL), c.model})
			ch := h.postAsync(context.Background(), c.path, c.body)
			up.send(t, ollamaText("ok"))
			up.send(t, ollamaDone)
			if resp := waitResp(t, ch); resp.StatusCode != 200 {
				t.Errorf("status = %d", resp.StatusCode)
			}
			if got := up.logprobs(); got != c.want {
				t.Errorf("logprobs = %v, want %v", got, c.want)
			}
		})
	}
}

// A passthrough client that asks for logprobs itself still gets every chunk.
func TestPassthroughForwardsProgressChunks(t *testing.T) {
	h, up, _ := progressHarness(t, nil)
	ch := h.postAsync(context.Background(), "/api/chat", `{"model":"local","messages":[{"role":"user","content":"hi"}],"logprobs":true`+toolsField+`}`)
	for _, l := range []string{ollamaProgress, ollamaProgress, ollamaWrite, ollamaDone} {
		up.send(t, l)
	}
	resp := waitResp(t, ch)
	b, _ := io.ReadAll(resp.Body)
	if n := strings.Count(string(b), `"logprobs"`); n != 3 {
		t.Errorf("%d chunks with logprobs, want 3: %s", n, b)
	}
}
