package upstream

import (
	"testing"
	"time"
)

func TestContextOverflow(t *testing.T) {
	cases := []struct {
		name   string
		status int
		code   string
		msg    string
		want   bool
	}{
		{"ollama v0.40", 400, "", "the prompt is longer than the context length currently available to the model; shorten the prompt, adjust the context length in settings, or use a model with a longer context length", true},
		{"ollama v0.12-v0.32", 400, "", "the input length exceeds the context length", true},
		{"ollama generate", 500, "", "input after truncation exceeds maximum context length", true},
		{"llama.cpp", 400, "exceed_context_size_error", "request (9000 tokens) exceeds the available context size (8192 tokens), try increasing it", true},
		{"llama.cpp, text only", 500, "", "request (9000 tokens) exceeds the available context size (8192 tokens), try increasing it", true},
		{"lm studio", 0, "", "Context size has been exceeded.", true},
		{"lm studio n_keep", 0, "", "The number of tokens to keep from the initial prompt is greater than the context length. Try to load the model with a larger context length, or provide a shorter input", true},
		{"lm studio old", 400, "", "<LM Studio error> Trying to keep the first 15857 tokens when context the overflows. However, the model is loaded with context length of only 4096 tokens, which is not enough.", true},
		{"vllm prompt", 400, "BadRequestError", "This model's maximum context length is 131072 tokens. However, your prompt contains 176344 input tokens, which exceeds this limit even without any output tokens. Please reduce the length of the input prompt.", true},
		{"vllm engine", 400, "BadRequestError", "The decoder prompt (length 5000) is longer than the maximum model length of 4096. Make sure that `max_model_len` is no smaller than the number of text tokens.", true},
		{"vllm input", 400, "", "Input length (5000) exceeds model's maximum context length (4096).", true},
		{"deepseek", 400, "invalid_request_error", "This model's maximum context length is 131072 tokens. However, you requested 131329 tokens (123137 in the messages, 8192 in the completion). Please reduce the length of the messages or completion.", true},
		{"anthropic", 400, "invalid_request_error", "prompt is too long: 210000 tokens > 200000 maximum", true},
		{"code only", 500, "context_length_exceeded", "Too long.", true},

		{"rate limit", 429, "", "Rate limit reached: too many tokens per minute", false},
		{"429 with overflow wording", 429, "rate_limit_exceeded", "This model's maximum context length is 1000 tokens", false},
		{"throttled in stream", 0, "", "Rate limit: prompt is too long for your tokens per minute", false},
		{"output limit", 400, "", "max_tokens must be less than 8192", false},
		{"body size", 413, "", "request entity too large", false},
		{"embedding batch", 500, "", "input is too large to process. increase the physical batch size", false},
		{"crash", 500, "", "model runner has unexpectedly stopped, this may be due to resource limitations", false},
		{"thinking", 400, "", `"qwen" does not support thinking`, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := (&HTTPError{Status: c.status, Code: c.code, Message: c.msg}).ContextOverflow(); got != c.want {
				t.Errorf("got %v, want %v", got, c.want)
			}
		})
	}
}

func TestParseRetryAfter(t *testing.T) {
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	for v, want := range map[string]time.Duration{
		"": 0, "7": 7 * time.Second, "-1": 0, "soon": 0, "99999999999": 7 * 24 * time.Hour,
		"Thu, 01 Jan 2026 00:01:00 GMT": time.Minute, "Wed, 31 Dec 2025 00:00:00 GMT": 0,
	} {
		if got := parseRetryAfter(v, now); got != want {
			t.Errorf("%q = %v, want %v", v, got, want)
		}
	}
}
