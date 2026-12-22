package upstream

// ThinkSupport describes the values an Ollama model accepts for "think".
type ThinkSupport struct {
	Supported bool     // the model can think
	Off       bool     // thinking can be turned off
	Levels    []string // named levels, weakest first; none = on/off only
	Default   string   // as a reasoning effort; "" = unknown
	// Guessed marks a thinking model whose accepted values Ollama does not
	// list. It is offered as on/off only.
	Guessed bool
}

// Efforts lists the reasoning efforts to offer to clients. A model without
// levels gets "high" for "on".
func (s *ThinkSupport) Efforts() []string {
	if s == nil || !s.Supported {
		return nil
	}
	var out []string
	if s.Off {
		out = append(out, "none")
	}
	if len(s.Levels) == 0 {
		return append(out, "high")
	}
	return append(out, s.Levels...)
}
