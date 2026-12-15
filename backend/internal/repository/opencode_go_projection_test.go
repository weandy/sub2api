//go:build unit

package repository

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/stretchr/testify/require"
)

func TestOpenCodeGoProjectionRepository(t *testing.T) {
	for _, mode := range []string{"shared", "manual", "stale", "rollback", "older_attempt"} {
		t.Run(mode, func(t *testing.T) {
			client, mock := newOllamaCloudUsageRepositoryTestClient(t)
			repo := newAccountRepositoryWithSQL(client, nil, nil)
			account := openCodeGoUsageRepositoryAccount()
			now := time.Date(2026, 8, 15, 9, 0, 0, 123, time.UTC)
			snapshot := &service.OpenCodeGoUsageSnapshot{Status: service.OpenCodeGoUsageStatusOK, FetchedAt: &now, LastAttemptAt: now, Data: &service.OpenCodeGoUsageData{Rolling: service.OpenCodeGoUsageWindow{Percent: 85, ResetsAt: now.Add(time.Hour)}}}
			manual := mode == "manual" || mode == "stale"
			if manual {
				account.Platform = service.PlatformOpenCodeGo
			}
			version := ""
			if mode == "stale" {
				version = now.Add(time.Second).Format(time.RFC3339Nano)
			}
			previous := openCodeGoSnapshotJSON()
			if mode == "older_attempt" {
				previous = `{"last_attempt_at":"2026-08-15T10:00:00Z"}`
			}
			mock.ExpectBegin()
			mock.ExpectQuery(`(?s)SELECT.*FOR NO KEY UPDATE`).WillReturnRows(sqlmock.NewRows([]string{"id", "anchor", "auto", "snapshot", "platform", "version"}).
				AddRow(17, true, `true`, previous, account.Platform, version).AddRow(18, false, `true`, previous, service.PlatformOpenCodeGo, ""))
			if mode == "stale" || mode == "older_attempt" {
				mock.ExpectRollback()
			} else {
				ids, projected, count := "{17,18}", "{18}", int64(2)
				if manual {
					ids, projected, count = "{17}", "{17}", 1
				}
				mock.ExpectExec(`(?s)UPDATE accounts.*ANY\(\$5\).*\$4::jsonb`).WithArgs(sqlmock.AnyArg(), "key", ids, sqlmock.AnyArg(), projected).WillReturnResult(sqlmock.NewResult(0, count))
				outbox := mock.ExpectExec("INSERT INTO scheduler_outbox")
				if mode == "rollback" {
					outbox.WillReturnError(errors.New("outbox unavailable"))
					mock.ExpectRollback()
				} else {
					outbox.WillReturnResult(sqlmock.NewResult(0, 1))
					mock.ExpectCommit()
				}
			}
			var err error
			if manual {
				err = repo.UpdateOpenCodeGoQuotaProjection(context.Background(), account, service.OpenCodeGoSchedulingExtra(snapshot))
			} else {
				err = repo.UpdateOpenCodeGoUsageSnapshot(context.Background(), account, snapshot)
			}
			switch mode {
			case "rollback":
				require.ErrorContains(t, err, "outbox unavailable")
			case "older_attempt", "stale":
				require.ErrorIs(t, err, service.ErrOpenCodeGoUsageStale)
			default:
				require.NoError(t, err)
			}
			require.NoError(t, mock.ExpectationsWereMet())
		})
	}
}

func TestOpenCodeGoProjectionRepositoryLockedEdit(t *testing.T) {
	for _, preserve := range []bool{true, false} {
		client, mock := newOllamaCloudUsageRepositoryTestClient(t)
		account := openCodeGoUsageRepositoryAccount()
		account.Platform = service.PlatformOpenCodeGo
		account.Extra["opencode_go_5h_used_percent"] = 1.0
		mock.ExpectQuery(`(?s)SELECT.*opencode_go_5h_used_percent.*FOR NO KEY UPDATE`).WillReturnRows(sqlmock.NewRows(openCodeGoMergeMockColumns()).
			AddRow(false, false, preserve, nil, nil, nil, nil, nil, nil, true, nil, nil, nil, nil, nil, []byte(`{"opencode_go_5h_used_percent":85}`)))
		extra, err := lockAndMergeAccountProbeExtra(context.Background(), client, account, service.AccountBillingSettingsUpdate{})
		require.NoError(t, err)
		if preserve {
			require.Equal(t, 85.0, extra["opencode_go_5h_used_percent"])
		} else {
			require.NotContains(t, extra, "opencode_go_5h_used_percent")
		}
		require.NoError(t, mock.ExpectationsWereMet())
	}
}

func TestSchedulerMetadataAccountOpenCodeGoProjection(t *testing.T) {
	now := time.Now().UTC()
	account := service.Account{ID: 4, Platform: service.PlatformOpenCodeGo, Type: service.AccountTypeAPIKey, Credentials: map[string]any{"account_scheduling_threshold": 85}, Extra: map[string]any{service.OpenCodeGoUsageSnapshotExtraKey: "omit", "opencode_go_private": true}}
	for _, key := range service.OpenCodeGoSchedulingExtraKeys() {
		account.Extra[key] = now.Add(72 * time.Hour).Format(time.RFC3339)
	}
	account.Extra["opencode_go_5h_used_percent"] = 85.0
	metadata := buildSchedulerMetadataAccount(account)
	require.Len(t, metadata.Extra, 7)
	require.NotContains(t, metadata.Extra, service.OpenCodeGoUsageSnapshotExtraKey)
	require.NotContains(t, metadata.Extra, "opencode_go_private")
	require.True(t, service.EvaluateAccountSchedulingThreshold(&metadata, nil, now).ShouldPause)
}
