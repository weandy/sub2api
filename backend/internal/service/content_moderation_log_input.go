package service

import (
	"context"
	"log/slog"
	"strings"

	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
)

const moderationInputPrefix = "content-moderation-input:v1:"

type ContentModerationLogInput struct {
	Source string `json:"source"`
	Text   string `json:"text"`
}

func (s *ContentModerationService) encryptLogInput(source, text string) string {
	if strings.TrimSpace(text) == "" || s.inputEncryptor == nil {
		return ""
	}
	ciphertext, err := s.inputEncryptor.Encrypt(moderationInputPrefix + source + "\n" + text)
	if err != nil {
		slog.Warn("content_moderation.input_encryption_failed")
		return ""
	}
	return ciphertext
}

func (s *ContentModerationService) GetLogInput(ctx context.Context, id int64) (*ContentModerationLogInput, error) {
	ciphertext, err := s.repo.GetLogInputCiphertext(ctx, id)
	if err != nil {
		return nil, infraerrors.InternalServer("MODERATION_INPUT_READ_FAILED", "Unable to read moderation input")
	}
	if ciphertext == "" {
		return nil, infraerrors.NotFound("MODERATION_INPUT_NOT_FOUND", "Moderation input unavailable")
	}
	if s.inputEncryptor != nil {
		plaintext, err := s.inputEncryptor.Decrypt(ciphertext)
		payload, valid := strings.CutPrefix(plaintext, moderationInputPrefix)
		source, text, found := strings.Cut(payload, "\n")
		if err == nil && valid && found && text != "" {
			switch source {
			case "moderation", "keyword", "hash", "image_prompt":
				return &ContentModerationLogInput{Source: source, Text: text}, nil
			}
		}
	}
	return nil, infraerrors.InternalServer("MODERATION_INPUT_DECRYPT_FAILED", "Unable to decrypt moderation input")
}
