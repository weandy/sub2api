package service

import "strings"

// GPT-6.2 appends top-level instructions after input and bills them as uncached input.
// Keep caller-owned system guidance in the conversation prefix as role:"developer"
// instead of relocating it to the uncached top-level instructions field.
func normalizeGPT62SystemMessages(reqBody map[string]any) bool {
	input, ok := reqBody["input"].([]any)
	if !ok {
		return false
	}
	modified := false
	for _, item := range input {
		message, ok := item.(map[string]any)
		if ok && message["role"] == "system" {
			message["role"] = "developer"
			modified = true
		}
	}
	return modified
}

// hasLeadingGPT62DeveloperPrefix reports whether input already begins with a
// non-empty developer message (optionally preceded by Responses Lite
// additional_tools declarations). Matches both plain string content (e.g. Pi /
// Chat compat) and structured content arrays (e.g. Codex 0.171+ input_text).
func hasLeadingGPT62DeveloperPrefix(input []any) bool {
	for _, item := range input {
		m, ok := item.(map[string]any)
		if !ok {
			return false
		}
		typ, _ := m["type"].(string)
		if typ == "additional_tools" {
			if _, ok := m["tools"].([]any); ok {
				continue
			}
			return false
		}
		role, _ := m["role"].(string)
		if role != "developer" {
			return false
		}
		if typ != "" && typ != "message" {
			return false
		}
		return developerMessageContentNonEmpty(m["content"])
	}
	return false
}

func developerMessageContentNonEmpty(content any) bool {
	switch v := content.(type) {
	case string:
		return strings.TrimSpace(v) != ""
	case []any:
		for _, part := range v {
			pm, ok := part.(map[string]any)
			if !ok {
				continue
			}
			if text, ok := pm["text"].(string); ok && strings.TrimSpace(text) != "" {
				return true
			}
		}
		return false
	default:
		return false
	}
}

// applyGPT62DefaultInstructions preserves caller-supplied developer prefixes and
// explicit non-empty top-level instructions. Only when top-level instructions are
// empty AND input has no leading developer message does it prepend the gateway's
// default Codex instructions into input[0] (cacheable developer prefix) while
// setting top-level instructions to "".
func applyGPT62DefaultInstructions(reqBody map[string]any, model string) bool {
	if !isInstructionsEmpty(reqBody) {
		return false
	}

	var input []any
	switch value := reqBody["input"].(type) {
	case nil:
	case []any:
		input = value
	case string:
		if strings.TrimSpace(value) != "" {
			input = []any{map[string]any{
				"type": "message", "role": "user", "content": value,
			}}
		}
	default:
		// Preserve invalid input for upstream validation rather than replacing
		// caller data with a default message.
		return false
	}

	insertedDefault := false
	if !hasLeadingGPT62DeveloperPrefix(input) {
		instructions := defaultCodexSynthInstructions(model)
		input = append([]any{map[string]any{
			"type": "message", "role": "developer", "content": instructions,
		}}, input...)
		reqBody["input"] = input
		insertedDefault = true
	}
	existing, present := reqBody["instructions"]
	reqBody["instructions"] = ""
	return insertedDefault || !present || existing != ""
}
