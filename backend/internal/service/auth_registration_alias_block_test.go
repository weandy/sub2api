//go:build unit

package service

import (
	"context"
	"errors"
	"testing"

	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
	"github.com/stretchr/testify/require"
)

func TestRegistrationEmailAliasBlocksFirstRegistrationAndCode(t *testing.T) {
	ctx := context.Background()
	repo := &userRepoStub{}
	svc := newAuthService(repo, map[string]string{
		SettingKeyRegistrationEnabled:   "true",
		SettingKeyInvitationCodeEnabled: "true",
	}, nil, nil)
	for _, email := range []string{"a+b@company.com", "+x@company.com", "a+@x.io", "a.b@GMAIL.COM", "a.b@GoogleMail.com."} {
		t.Run(email, func(t *testing.T) {
			_, _, err := svc.Register(ctx, email, "password")
			require.Equal(t, "EMAIL_ALIAS_NOT_ALLOWED", infraerrors.Reason(err))
			require.Equal(t, "EMAIL_ALIAS_NOT_ALLOWED", infraerrors.Reason(svc.SendVerifyCode(ctx, email)))
			_, err = svc.SendVerifyCodeAsync(ctx, email)
			require.Equal(t, "EMAIL_ALIAS_NOT_ALLOWED", infraerrors.Reason(err))
			require.Empty(t, repo.created)
		})
	}
}

func TestRegistrationEmailAliasShapesAndSettings(t *testing.T) {
	ctx := context.Background()
	for _, email := range []string{"first.last@company.com", "ab@googlemail.com", "a.b@sub.gmail.com", "a.b@gmail.com.example", "a+b", "a+b@@gmail.com"} {
		require.False(t, isRegistrationEmailAlias(email), email)
	}
	for _, tc := range []struct {
		raw     string
		err     error
		enabled bool
	}{
		{"", nil, true}, {"TRUE", nil, true}, {"true", nil, true},
		{"0", nil, true}, {" false", nil, true}, {"FALSE", nil, true},
		{"false", errors.New("read failed"), true}, {"false", nil, false},
	} {
		repo := &settingRepoStub{values: map[string]string{SettingKeyRegistrationEmailAliasBlockEnabled: tc.raw}, err: tc.err}
		svc := &AuthService{settingService: &SettingService{settingRepo: repo}}
		require.NoError(t, svc.validateNewRegistrationEmailAlias(ctx, "first.last@example.com"))
		require.Zero(t, repo.getValueCalls)
		err := svc.validateNewRegistrationEmailAlias(ctx, "first+last@example.com")
		if tc.enabled {
			require.ErrorIs(t, err, ErrEmailAliasNotAllowed)
		} else {
			require.NoError(t, err)
		}
		require.Equal(t, 1, repo.getValueCalls)
	}
}

func TestRegistrationEmailAliasOAuthSignup(t *testing.T) {
	ctx := context.Background()
	svc := newAuthService(&userRepoStub{}, map[string]string{
		SettingKeyRegistrationEnabled: "true",
	}, &emailCacheStub{}, nil)

	_, err := svc.SendPendingOAuthVerifyCode(ctx, `"Display" <foo.bar@gmail.com>`)
	require.ErrorIs(t, err, ErrEmailAliasNotAllowed)
	_, _, err = svc.RegisterOAuthEmailAccount(ctx, "foo+bar@example.org", "password", "code", "", "oidc")
	require.ErrorIs(t, err, ErrEmailAliasNotAllowed)
	_, _, err = svc.RegisterVerifiedOAuthEmailAccount(ctx, `"odd@name+tag"@example.org`, "password", "", "github")
	require.ErrorIs(t, err, ErrEmailAliasNotAllowed)
	_, err = svc.createEmailOAuthUser(ctx, "foo.bar@gmail.com", "test", "oidc", "", "")
	require.ErrorIs(t, err, ErrEmailAliasNotAllowed)
	require.NoError(t, svc.validateParsedRegistrationEmailAlias(ctx, "foo.bar@company.org"))
}
