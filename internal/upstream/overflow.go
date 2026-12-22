package upstream

import (
	"encoding/json"
	"regexp"
	"strings"
)

// CodeContextOverflow is the error code clients understand as "the conversation
// no longer fits the model's context".
const CodeContextOverflow = "context_length_exceeded"

// overflowCodes are upstream error codes and types meaning a context overflow.
var overflowCodes = map[string]bool{
	CodeContextOverflow:             true,
	"model_context_window_exceeded": true,
	"exceed_context_size_error":     true, // llama.cpp (type)
}

// overflowText matches overflow messages of upstreams that send no usable code.
var overflowText = regexp.MustCompile(`(?i)` + strings.Join([]string{
	// Ollama
	`prompt is longer than the context length`,
	`input length exceeds the context length`,
	`input (?:after truncation )?exceeds maximum context length`,
	// llama.cpp, also relayed by Ollama
	`exceeds the available context size`,
	// LM Studio
	`context size has been exceeded`,
	`tokens to keep from the initial prompt is greater than the context length`,
	`trying to keep the first \d+ tokens when context the overflows`,
	// vLLM, DeepSeek, OpenAI
	`maximum context length is \d+`,
	`longer than the maximum model length of \d+`,
	`exceeds model's maximum context length`,
	// Anthropic
	`prompt is too long`,
	// other gateways
	`context[_ ]length[_ ]exceeded`,
	`context window exceeded`,
	`exceeds the context window`,
}, "|"))

// notOverflowText excludes throttling that talks about tokens.
var notOverflowText = regexp.MustCompile(`(?i)rate limit|too many requests|tokens per (?:minute|day)`)

// isContextOverflow classifies an upstream error. status is 0 for errors inside
// a 200 response.
func isContextOverflow(status int, code, message string) bool {
	if overflowCodes[strings.ToLower(code)] {
		return true
	}
	if strings.Contains(strings.ToLower(code), "rate_limit") {
		return false
	}
	switch status {
	case 401, 403, 404, 429:
		return false
	}
	return overflowText.MatchString(message) && !notOverflowText.MatchString(message)
}

// ContextOverflow reports whether the upstream rejected the request because it
// exceeds the model's context length.
func (e *HTTPError) ContextOverflow() bool { return isContextOverflow(e.Status, e.Code, e.Message) }

// ContextOverflow is like HTTPError.ContextOverflow.
func (e *StreamError) ContextOverflow() bool { return isContextOverflow(0, e.Code, e.Message) }

// errorCode extracts a machine-readable code from an error object: "code" when it
// is a string (some servers repeat the HTTP status there), else "type".
func errorCode(raw json.RawMessage) string {
	var o struct {
		Code any    `json:"code"`
		Type string `json:"type"`
	}
	if json.Unmarshal(raw, &o) != nil {
		return ""
	}
	if s, ok := o.Code.(string); ok && s != "" {
		return s
	}
	return o.Type
}

// streamError builds a StreamError from an "error" value (object or string).
func streamError(raw json.RawMessage) *StreamError {
	return &StreamError{Message: errorMessage(raw), Code: errorCode(raw)}
}
