package service

import (
	"bytes"
	"context"
)

type openAITextCount struct {
	ascii, other int
}

func (n *openAITextCount) add(text string) {
	for i := 0; i < len(text); i++ {
		if text[i] < 0x80 {
			n.ascii++
		} else {
			n.other++
		}
	}
}

func (n openAITextCount) size() int { return n.ascii + n.other }

func (n openAITextCount) tokens() int { return (n.ascii+2)/3 + (n.other+1)/2 }

// Count the final uncompressed wire payload. Only counters survive the attempt.
func meterOpenAIInput(ctx context.Context, body []byte) {
	if p := openAIPurchaseFromContext(ctx); p != nil && p.tokenBilled {
		p.inputTokens = estimateOpenAIInputTokensConservative(body)
	}
}

func estimateOpenAIInputTokensConservative(body []byte) int {
	const imageTokens = 1600
	const largeField = 64 << 10
	var n openAITextCount
	images := 0
	for i := 0; i < len(body); i++ {
		if body[i] != '"' {
			if body[i] < 0x80 {
				n.ascii++
			} else {
				n.other++
			}
			continue
		}
		end := i + 1
		for end < len(body) && body[end] != '"' {
			end++
		}
		if end >= len(body) {
			if body[i] < 0x80 {
				n.ascii++
			} else {
				n.other++
			}
			continue
		}
		field := body[i+1 : end]
		isImage := false
		if header, data, ok := bytes.Cut(field, []byte(";base64,")); ok && len(data) > 0 {
			isImage = bytes.HasPrefix(header, []byte("data:image/")) || bytes.HasPrefix(header, []byte("data:image\\/"))
		}
		if isImage || (len(field) >= largeField && isOpenAIBase64Field(field)) {
			if isImage || len(field) >= largeField {
				images++
			}
			i = end
			continue
		}
		for _, b := range field {
			if b < 0x80 {
				n.ascii++
			} else {
				n.other++
			}
		}
		i = end
	}
	return max(1, n.tokens()+images*imageTokens)
}

func isOpenAIBase64Field(field []byte) bool {
	for _, b := range field {
		if b >= 'a' && b <= 'z' || b >= 'A' && b <= 'Z' || b >= '0' && b <= '9' {
			continue
		}
		switch b {
		case '+', '/', '=', '-', '_':
		default:
			return false
		}
	}
	return true
}
