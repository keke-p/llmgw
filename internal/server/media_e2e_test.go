package server

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// pdfB64 is the start of a PDF file ("%PDF-1.4\n").
const pdfB64 = "JVBERi0xLjQK"

// Files (PDF) and text documents sent in Anthropic format reach an
// OpenAI-compatible upstream as file / text parts.
func TestAnthropicDocumentViaOpenAI(t *testing.T) {
	h := newHarness(t)
	var got map[string]any
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		json.NewDecoder(r.Body).Decode(&got)
		writeSSE(w, `{"choices":[{"index":0,"delta":{"content":"ok"},"finish_reason":"stop"}]}`, `[DONE]`)
	}))
	defer up.Close()
	h.alias("claude-sonnet-4-5", tgt{h.provider("lms", "openai_compatible", up.URL), "real"})

	resp, b := h.mustPost("/v1/messages", `{"model":"claude-sonnet-4-5","max_tokens":10,"messages":[
		{"role":"user","content":[
			{"type":"document","title":"a.pdf","source":{"type":"base64","media_type":"application/pdf","data":"`+pdfB64+`"}},
			{"type":"document","source":{"type":"text","media_type":"text/plain","data":"memo"}},
			{"type":"text","text":"summarize"}]}]}`)
	if resp.StatusCode != 200 {
		t.Fatalf("%d %s", resp.StatusCode, b)
	}
	parts := got["messages"].([]any)[0].(map[string]any)["content"].([]any)
	if len(parts) != 3 {
		t.Fatalf("parts = %v", parts)
	}
	f := parts[0].(map[string]any)
	if f["type"] != "file" || f["file"].(map[string]any)["file_data"] != "data:application/pdf;base64,"+pdfB64 ||
		f["file"].(map[string]any)["filename"] != "a.pdf" {
		t.Errorf("file part = %v", f)
	}
	if p := parts[1].(map[string]any); p["type"] != "text" || p["text"] != "memo" {
		t.Errorf("text document = %v", p)
	}
}

// An upstream that cannot take files gets no request; the client gets a 400 in
// its own error format instead of a silently truncated prompt.
func TestFileRejectedForOllama(t *testing.T) {
	h := newHarness(t)
	called := false
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { called = true }))
	defer up.Close()
	h.alias("m", tgt{h.provider("ol", "ollama", up.URL), "qwen"})

	resp, b := h.mustPost("/v1/chat/completions", `{"model":"m","messages":[{"role":"user","content":[
		{"type":"file","file":{"filename":"a.pdf","file_data":"data:application/pdf;base64,`+pdfB64+`"}}]}]}`)
	if resp.StatusCode != 400 || !strings.Contains(b, "not supported by Ollama") {
		t.Errorf("%d %s", resp.StatusCode, b)
	}
	if called {
		t.Error("upstream must not be called")
	}

	// A text file is expanded to text, so Ollama can read it.
	up2 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var got map[string]any
		json.NewDecoder(r.Body).Decode(&got)
		if c := got["messages"].([]any)[0].(map[string]any)["content"]; c != "a,b\n1,2" {
			t.Errorf("content = %q", c)
		}
		writeLines(w, ollamaText("ok"), ollamaDone)
	}))
	defer up2.Close()
	h.alias("m2", tgt{h.provider("ol2", "ollama", up2.URL), "qwen"})
	resp, b = h.mustPost("/v1/chat/completions", `{"model":"m2","messages":[{"role":"user","content":[
		{"type":"file","file":{"filename":"t.csv","file_data":"data:text/csv;base64,YSxiCjEsMg=="}}]}]}`)
	if resp.StatusCode != 200 {
		t.Errorf("text file: %d %s", resp.StatusCode, b)
	}
}
