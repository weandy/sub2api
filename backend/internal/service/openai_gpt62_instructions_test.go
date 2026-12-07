package service

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestGPT62_PreservesCodexDeveloperPrefixWithoutDuplicateDefault(t *testing.T) {
	reqBody := map[string]any{
		"model": "gpt-6.2-sol",
		"input": []any{
			map[string]any{
				"type":  "additional_tools",
				"role":  "developer",
				"tools": []any{map[string]any{"type": "function", "name": "shell"}},
			},
			map[string]any{
				"type": "message",
				"role": "developer",
				"content": []any{
					map[string]any{"type": "input_text", "text": "Client Codex base prompt"},
				},
			},
			map[string]any{
				"type": "message",
				"role": "user",
				"content": []any{
					map[string]any{"type": "input_text", "text": "hello"},
				},
			},
		},
	}

	res := applyCodexOAuthTransformWithOptions(reqBody, codexOAuthTransformOptions{
		IsCodexCLI:                          true,
		OmitPromotedSystemMessagesFromInput: true,
	})
	require.Nil(t, res.Error)
	require.Equal(t, "", reqBody["instructions"])

	input, ok := reqBody["input"].([]any)
	require.True(t, ok)
	require.Len(t, input, 3, "must not prepend redundant default developer message")
	devMsg := input[1].(map[string]any)
	require.Equal(t, "developer", devMsg["role"])
}

func TestGPT62_PreservesPlainStringDeveloperPrefix(t *testing.T) {
	reqBody := map[string]any{
		"model": "gpt-6.2-astra",
		"input": []any{
			map[string]any{"type": "message", "role": "developer", "content": "Custom Pi agent instructions"},
			map[string]any{"type": "message", "role": "user", "content": "hi"},
		},
	}

	require.True(t, applyGPT62DefaultInstructions(reqBody, "gpt-6.2-astra"))
	require.Equal(t, "", reqBody["instructions"])
	input := reqBody["input"].([]any)
	require.Len(t, input, 2, "must preserve existing plain-string developer prefix without prepending default")
	require.Equal(t, "Custom Pi agent instructions", input[0].(map[string]any)["content"])

	// Second pass must be idempotent.
	require.False(t, applyGPT62DefaultInstructions(reqBody, "gpt-6.2-astra"))
	require.Len(t, reqBody["input"].([]any), 2)
}

func TestGPT62_ChatCompletionsSystemConvertedToDeveloperInPlace(t *testing.T) {
	reqBody := map[string]any{
		"model": "gpt-6.2-sol",
		"input": []any{
			map[string]any{"type": "message", "role": "system", "content": "Large 27k system prompt"},
			map[string]any{"type": "message", "role": "user", "content": "question"},
		},
	}

	res := applyCodexOAuthTransformWithOptions(reqBody, codexOAuthTransformOptions{
		SkipDefaultInstructions:             true,
		OmitPromotedSystemMessagesFromInput: true,
	})
	require.Nil(t, res.Error)
	ensureCodexOAuthInstructionsField(reqBody)

	require.Equal(t, "", reqBody["instructions"], "system prompt must not be relocated to uncached top-level instructions on GPT-6.2")
	input := reqBody["input"].([]any)
	require.Len(t, input, 2)
	first := input[0].(map[string]any)
	require.Equal(t, "developer", first["role"])
	require.Equal(t, "Large 27k system prompt", first["content"])
}

func TestGPT62_BareInputPrependsCacheableDeveloperDefaultOnce(t *testing.T) {
	reqBody := map[string]any{
		"model": "gpt-6.2-sol",
		"input": []any{
			map[string]any{"type": "message", "role": "user", "content": "hello"},
		},
	}

	require.True(t, applyGPT62DefaultInstructions(reqBody, "gpt-6.2-sol"))
	require.Equal(t, "", reqBody["instructions"])
	input := reqBody["input"].([]any)
	require.Len(t, input, 2)
	first := input[0].(map[string]any)
	require.Equal(t, "developer", first["role"])
	require.Equal(t, defaultCodexSynthInstructions("gpt-6.2-sol"), first["content"])

	// Second pass (e.g. OAuth transform after pre-transform) must not duplicate.
	res := applyCodexOAuthTransformWithOptions(reqBody, codexOAuthTransformOptions{})
	require.Nil(t, res.Error)
	require.Equal(t, "", reqBody["instructions"])
	require.Len(t, reqBody["input"].([]any), 2)
}

func TestGPT62_ExplicitInstructionsPreserved(t *testing.T) {
	reqBody := map[string]any{
		"model":        "gpt-6.2-sol",
		"instructions": "Follow the user instructions concisely.",
		"input": []any{
			map[string]any{"type": "message", "role": "user", "content": "Reply ONLY: OK_0"},
		},
	}

	res := applyCodexOAuthTransformWithOptions(reqBody, codexOAuthTransformOptions{})
	require.Nil(t, res.Error)
	require.Equal(t, "Follow the user instructions concisely.", reqBody["instructions"])
	require.Len(t, reqBody["input"].([]any), 1)
}

func TestNonGPT62_RetainsLegacyInstructionsBehavior(t *testing.T) {
	reqBody := map[string]any{
		"model": "gpt-5.4",
		"input": []any{
			map[string]any{"type": "message", "role": "system", "content": "Legacy system prompt"},
			map[string]any{"type": "message", "role": "user", "content": "hi"},
		},
	}

	res := applyCodexOAuthTransformWithOptions(reqBody, codexOAuthTransformOptions{
		SkipDefaultInstructions:             true,
		OmitPromotedSystemMessagesFromInput: true,
	})
	require.Nil(t, res.Error)
	require.Equal(t, "Legacy system prompt", reqBody["instructions"])
	require.Len(t, reqBody["input"].([]any), 1)
}

func TestHasCodexDeveloperPrefix(t *testing.T) {
	withPrefix := []byte(`{"input":[{"type":"additional_tools","role":"developer","tools":[]},{"type":"message","role":"developer","content":[{"type":"input_text","text":"base"}]}]}`)
	require.True(t, hasCodexDeveloperPrefix(withPrefix))

	userFirst := []byte(`{"input":[{"type":"message","role":"user","content":[{"type":"input_text","text":"hi"}]}]}`)
	require.False(t, hasCodexDeveloperPrefix(userFirst))

	emptyDev := []byte(`{"input":[{"type":"message","role":"developer","content":[{"type":"input_text","text":"   "}]}]}`)
	require.False(t, hasCodexDeveloperPrefix(emptyDev))
}
