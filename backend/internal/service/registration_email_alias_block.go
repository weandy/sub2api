package service

import (
	"context"
	"strings"

	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
)

var ErrEmailAliasNotAllowed = infraerrors.BadRequest(
	"EMAIL_ALIAS_NOT_ALLOWED", "Email aliases are not allowed for registration.",
)

func isRegistrationEmailAlias(email string) bool {
	local, domain, ok := splitEmailForPolicy(email)
	return ok && hasRegistrationAlias(local, domain)
}

func hasRegistrationAlias(local, domain string) bool {
	return strings.Contains(local, "+") || (isGmailFamilyDomain(domain) && strings.Contains(local, "."))
}

func (s *SettingService) IsRegistrationEmailAliasBlockEnabled(ctx context.Context) bool {
	if s == nil || s.settingRepo == nil {
		return true
	}
	value, err := s.settingRepo.GetValue(ctx, SettingKeyRegistrationEmailAliasBlockEnabled)
	return err != nil || parseRegistrationEmailAliasBlockEnabled(value)
}

func (s *AuthService) validateNewRegistrationEmailAlias(ctx context.Context, email string) error {
	if isRegistrationEmailAlias(email) && s.settingService.IsRegistrationEmailAliasBlockEnabled(ctx) {
		return ErrEmailAliasNotAllowed
	}
	return nil
}

// net/mail 解析后的本地部分可以包含 @，域名从最后一个 @ 起分隔。
func (s *AuthService) validateParsedRegistrationEmailAlias(ctx context.Context, address string) error {
	at := strings.LastIndexByte(address, '@')
	if at > 0 && at+1 < len(address) &&
		hasRegistrationAlias(address[:at], strings.ToLower(strings.TrimRight(address[at+1:], "."))) &&
		s.settingService.IsRegistrationEmailAliasBlockEnabled(ctx) {
		return ErrEmailAliasNotAllowed
	}
	return nil
}
