package service

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestResolveAccountTestTextPrompt(t *testing.T) {
	text, isCustom := resolveAccountTestTextPrompt()
	require.Equal(t, "hi", text)
	require.False(t, isCustom)

	text, isCustom = resolveAccountTestTextPrompt("   ")
	require.Equal(t, "hi", text)
	require.False(t, isCustom)

	text, isCustom = resolveAccountTestTextPrompt("  请只输出最终整数答案。 ")
	require.Equal(t, "请只输出最终整数答案。", text)
	require.True(t, isCustom)
}

func TestCreateOpenAITestPayload_CustomPrompt(t *testing.T) {
	defaultPayload := createOpenAITestPayload("gpt-6.3-astra", false)
	inputItems := defaultPayload["input"].([]map[string]any)
	contentItems := inputItems[0]["content"].([]map[string]any)
	require.Equal(t, "hi", contentItems[0]["text"])

	customPrompt := "Draw a pelican riding a bicycle using inline SVG."
	customPayload := createOpenAITestPayload("gpt-6.3-astra", true, customPrompt)
	customInput := customPayload["input"].([]map[string]any)
	customContent := customInput[0]["content"].([]map[string]any)
	require.Equal(t, customPrompt, customContent[0]["text"])
	require.Equal(t, false, customPayload["store"])
}

func TestCreateClaudeAndBedrockTestPayloads_CustomPromptMaxTokens(t *testing.T) {
	customPrompt := "请只输出最终整数答案。"

	defaultClaude, err := createTestPayload("claude-sonnet-4-6")
	require.NoError(t, err)
	require.Equal(t, 1024, defaultClaude["max_tokens"])
	defaultMsgs := defaultClaude["messages"].([]map[string]any)
	defaultBlocks := defaultMsgs[0]["content"].([]map[string]any)
	require.Equal(t, "hi", defaultBlocks[0]["text"])

	customClaude, err := createTestPayload("claude-sonnet-4-6", customPrompt)
	require.NoError(t, err)
	require.Equal(t, customPromptTestMaxTokens, customClaude["max_tokens"])
	customMsgs := customClaude["messages"].([]map[string]any)
	customBlocks := customMsgs[0]["content"].([]map[string]any)
	require.Equal(t, customPrompt, customBlocks[0]["text"])

	officialAPIKeyAcc := &Account{
		Platform: PlatformAnthropic,
		Type:     AccountTypeAPIKey,
		Credentials: map[string]any{
			"api_key":  "sk-ant-test",
			"base_url": "https://api.anthropic.com",
		},
	}
	defaultOfficial, err := createClaudeAccountTestPayload(officialAPIKeyAcc, "claude-sonnet-4-6")
	require.NoError(t, err)
	require.Equal(t, 128, defaultOfficial["max_tokens"])
	require.Equal(t, "hi", defaultOfficial["messages"].([]map[string]any)[0]["content"])

	customOfficial, err := createClaudeAccountTestPayload(officialAPIKeyAcc, "claude-sonnet-4-6", customPrompt)
	require.NoError(t, err)
	require.Equal(t, customPromptTestMaxTokens, customOfficial["max_tokens"])
	require.Equal(t, customPrompt, customOfficial["messages"].([]map[string]any)[0]["content"])

	defaultBedrock := buildBedrockTestPayload("claude-sonnet-4-6")
	require.Equal(t, 256, defaultBedrock["max_tokens"])
	require.Equal(t, "hi", defaultBedrock["messages"].([]map[string]any)[0]["content"].([]map[string]any)[0]["text"])

	customBedrock := buildBedrockTestPayload("claude-sonnet-4-6", customPrompt)
	require.Equal(t, customPromptTestMaxTokens, customBedrock["max_tokens"])
	require.Equal(t, customPrompt, customBedrock["messages"].([]map[string]any)[0]["content"].([]map[string]any)[0]["text"])
}
