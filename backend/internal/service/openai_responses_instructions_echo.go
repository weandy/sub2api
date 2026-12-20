package service

import (
	"bytes"
	"encoding/json"
	"strings"

	"github.com/gin-gonic/gin"
	"github.com/tidwall/gjson"
	"github.com/tidwall/sjson"
)

// Responses 的 response 对象回显上游实际收到的 instructions。网关补写、追加或
// 搬运 instructions 后，回显按客户端请求里的原始取值还原；客户端未传时还原为 null。

const openAIResponsesClientInstructionsKey = "openai_responses_client_instructions"

var openAIResponsesInstructionsFieldMarker = []byte(`"instructions"`)

// Snapshot the client value before forwarding. Providers may add instructions
// even when neither the client nor the gateway supplied them.
func rememberOpenAIResponsesClientInstructions(c *gin.Context, body []byte) {
	if c == nil {
		return
	}
	raw := "null"
	if bytes.Contains(body, openAIResponsesInstructionsFieldMarker) || JSONMayEscapePlainASCII(body) {
		if value := gjson.GetBytes(body, "instructions"); value.Exists() {
			raw = compactOpenAIResponsesInstructionsRaw(value.Raw)
		}
	}
	c.Set(openAIResponsesClientInstructionsKey, raw)
}

// compactOpenAIResponsesInstructionsRaw 去掉 JSON 值里的格式空白；无法解析时
// 返回 null。
func compactOpenAIResponsesInstructionsRaw(raw string) string {
	var buf bytes.Buffer
	if err := json.Compact(&buf, []byte(raw)); err != nil {
		return "null"
	}
	return buf.String()
}

func openAIResponsesInstructionsEchoRestoreValue(c *gin.Context) string {
	if c != nil {
		if raw := c.GetString(openAIResponsesClientInstructionsKey); raw != "" {
			return raw
		}
	}
	return "null"
}

func restoreOpenAIResponsesInstructionsAtPath(data []byte, path, restore string) []byte {
	if !bytes.Contains(data, openAIResponsesInstructionsFieldMarker) && !JSONMayEscapePlainASCII(data) {
		return data
	}
	if current := gjson.GetBytes(data, path); !current.Exists() || current.Raw == restore {
		return data
	}
	restored, err := sjson.SetRawBytes(data, path, []byte(restore))
	if err != nil {
		return data
	}
	return restored
}

// restoreOpenAIResponsesInstructionsEchoInEvent 还原单个 SSE 事件里
// response.instructions 的回显。
func restoreOpenAIResponsesInstructionsEchoInEvent(c *gin.Context, data []byte) []byte {
	return restoreOpenAIResponsesInstructionsEchoInResponse(c, data)
}

// restoreOpenAIResponsesInstructionsEchoInResponse 还原非流式 response 对象里
// instructions 的回显。
func restoreOpenAIResponsesInstructionsEchoInResponse(c *gin.Context, body []byte) []byte {
	restore := openAIResponsesInstructionsEchoRestoreValue(c)
	body = restoreOpenAIResponsesInstructionsAtPath(body, "instructions", restore)
	return restoreOpenAIResponsesInstructionsAtPath(body, "response.instructions", restore)
}

// restoreOpenAIResponsesInstructionsEchoInSSEBody 逐个 data 行还原整段 SSE 文本里的回显。
func restoreOpenAIResponsesInstructionsEchoInSSEBody(c *gin.Context, body string) string {
	if !strings.Contains(body, "instructions") && !strings.Contains(body, "\\u") {
		return body
	}
	lines := strings.Split(body, "\n")
	changed := false
	for i, line := range lines {
		data, ok := extractOpenAISSEDataLine(line)
		if !ok {
			continue
		}
		restored := restoreOpenAIResponsesInstructionsEchoInEvent(c, []byte(data))
		if string(restored) == data {
			continue
		}
		lines[i] = "data: " + string(restored)
		changed = true
	}
	if !changed {
		return body
	}
	return strings.Join(lines, "\n")
}
