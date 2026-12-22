package lmstudio

import (
	"net/http"
	"slices"

	"llmgw/internal/store"
)

// modelInfo serves a LiteLLM compatible GET /v1/model/info. Clients that
// discover models the LiteLLM way (OpenCode with provider key "litellm") read
// capabilities, limits and reasoning efforts from it. The detection is the same
// as for /api/v1/models, but this format can also say "unknown" (null or
// absent), which lets clients fall back to their own model catalog.
func (h *Handler) modelInfo(w http.ResponseWriter, r *http.Request) {
	entries, ok := h.describeAll(w, r)
	if !ok {
		return
	}
	data := make([]map[string]any, 0, len(entries))
	for _, e := range entries {
		data = append(data, liteLLMEntry(e))
	}
	writeJSON(w, map[string]any{"data": data})
}

// liteLLMEntry converts a described alias to a LiteLLM deployment entry. It must
// not reveal the provider's name, URL or key; the only upstream detail is the
// model name, which clients look up in their catalog.
func liteLLMEntry(e described) map[string]any {
	m := e.Model
	caps, _ := m["capabilities"].(map[string]any)
	tools, _ := caps["trained_for_tool_use"].(bool)
	mode := "chat"
	if t, _ := m["type"].(string); t == "embedding" {
		mode = "embedding"
	}
	info := map[string]any{
		"mode":                      mode,
		"max_input_tokens":          contextLength(m),
		"max_output_tokens":         nil,
		"supports_function_calling": tools,
		"supports_vision":           nil,
		"supports_pdf_input":        nil,
	}
	var target *store.Target
	if len(e.Alias.Targets) > 0 {
		target = &e.Alias.Targets[0]
	}
	if e.VisionKnown {
		info["supports_vision"], _ = caps["vision"].(bool)
		if target != nil && target.Provider.Type == store.ProviderOllama {
			info["supports_pdf_input"] = false // rejected on the conversion path
		}
	}
	if e.Info.PDF != nil {
		info["supports_pdf_input"] = *e.Info.PDF
	}
	if n := e.Info.MaxOutputTokens; n != nil {
		info["max_output_tokens"] = *n
	}
	if e.Info.BaseModel != "" {
		info["base_model"] = e.Info.BaseModel
	}
	addReasoning(info, e)
	out := map[string]any{"model_name": e.Alias.Name, "model_info": info}
	if target != nil {
		out["litellm_params"] = map[string]any{"model": target.UpstreamModel}
	}
	return out
}

// addReasoning adds the reasoning fields that are known: the manual overrides,
// else what was detected. Efforts are only those llmgw can translate for the
// upstream.
func addReasoning(info map[string]any, e described) {
	var supported *bool
	var efforts []string
	var def string
	if t := e.Think; t != nil {
		supported, efforts, def = &t.Supported, t.Efforts(), t.Default
	}
	if len(e.Info.ReasoningEfforts) > 0 {
		yes := true
		supported, efforts = &yes, e.Info.ReasoningEfforts
	}
	if e.Info.DefaultReasoningEffort != "" {
		def = e.Info.DefaultReasoningEffort
	}
	if e.Info.Reasoning != nil {
		supported = e.Info.Reasoning
	}
	if supported == nil {
		return
	}
	info["supports_reasoning"] = *supported
	if !*supported {
		return
	}
	if len(efforts) > 0 {
		info["reasoning_effort_levels"] = efforts
	}
	if def != "" && (len(efforts) == 0 || slices.Contains(efforts, def)) {
		info["default_reasoning_effort"] = def
	}
}

// contextLength is the context length clients derive from an LM Studio entry:
// the smallest loaded instance's, else max_context_length; nil when unknown.
func contextLength(m Model) any {
	least := 0
	if insts, ok := m["loaded_instances"].([]any); ok {
		for _, i := range insts {
			o, _ := i.(map[string]any)
			cfg, _ := o["config"].(map[string]any)
			if n := toInt(cfg["context_length"]); n > 0 && (least == 0 || n < least) {
				least = n
			}
		}
	}
	if least > 0 {
		return least
	}
	if n := toInt(m["max_context_length"]); n > 0 {
		return n
	}
	return nil
}
