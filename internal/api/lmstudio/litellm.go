package lmstudio

import "net/http"

// modelInfo serves a LiteLLM compatible GET /v1/model/info. Clients that
// discover models the LiteLLM way (OpenCode with provider key "litellm") read
// tool use, image and PDF input and the context length from it. The values
// are the same as in /api/v1/models; PDF input comes only from the alias
// overrides because no upstream reports it.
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

// liteLLMEntry converts a described alias to a LiteLLM deployment entry.
func liteLLMEntry(e described) map[string]any {
	m := e.Model
	caps, _ := m["capabilities"].(map[string]any)
	tools, _ := caps["trained_for_tool_use"].(bool)
	vision, _ := caps["vision"].(bool)
	mode := "chat"
	if t, _ := m["type"].(string); t == "embedding" {
		mode = "embedding"
	}
	info := map[string]any{
		"mode":                      mode,
		"max_input_tokens":          contextLength(m),
		"max_output_tokens":         nil,
		"supports_function_calling": tools,
		"supports_vision":           vision,
		"supports_pdf_input":        e.Info.PDF != nil && *e.Info.PDF,
	}
	return map[string]any{"model_name": e.Alias.Name, "model_info": info}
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
