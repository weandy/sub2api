//go:build unit

package service

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"path/filepath"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/adminaccess"
	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
	"github.com/stretchr/testify/require"
)

func TestOpsDiagnosticsScopeAndCoverage(t *testing.T) {
	root := t.TempDir()
	t.Setenv("DATA_DIR", root)
	db, err := sql.Open("sqlite", filepath.Join(root, "responses-diagnostics.sqlite"))
	require.NoError(t, err)
	defer db.Close()
	_, err = db.Exec(`
    CREATE TABLE metadata(start,until,salt,parse_errors);
    INSERT INTO metadata VALUES(1,2000,'test',0);
    CREATE TABLE traffic(at,size,requests);
    INSERT INTO traffic VALUES(300,'>20MB',7);
    INSERT INTO traffic VALUES(120,'>20MB',3);
    CREATE TABLE large(at,edge,status,user_tag,account_tag,data);
    INSERT INTO large VALUES(130,'LAX',499,NULL,NULL,NULL),
        (140,NULL,NULL,NULL,NULL,'{"complete":true,"body_read":500}'),
        (150,'LAX',400,NULL,NULL,'{"complete":false,"body_read":95000}');`)
	require.NoError(t, err)
	tag := func(key string) []byte {
		h := hmac.New(sha256.New, []byte("test"))
		h.Write([]byte(key))
		return h.Sum(nil)
	}
	_, err = db.Exec(`INSERT INTO large VALUES(160,'LAX',200,?,?,
        '{"complete":true,"body_read":60000,"write":90,"shape":{"text":"0-1KB"},"secret":98765}')`, tag("user:3"), tag("account:1"))
	require.NoError(t, err)
	svc := &OpsService{accountRepo: &stubQuotaAccountRepo{accounts: map[int64]*Account{
		1: {ID: 1, GroupIDs: []int64{1}, Platform: PlatformOpenAI, Type: AccountTypeOAuth},
		2: {ID: 2, GroupIDs: []int64{2}, Platform: PlatformOpenAI, Type: AccountTypeOAuth},
	}}}
	read := func(ctx context.Context, view string, target int64) (*DiagnosticsResult, error) {
		return svc.RequestDiagnostics(ctx, view, time.Unix(0, 0), time.Unix(300, 0), target, false)
	}
	ctx := adminaccess.WithPrincipal(context.Background(), &adminaccess.Principal{Policy: adminaccess.Policy{GlobalPermissions: []string{"ops.diagnostics.read"}}})
	for _, view := range []string{"edges", "shapes", "requests", "users", "upstreams"} {
		_, err = read(ctx, view, 1)
		require.Equal(t, 403, infraerrors.Code(err), view)
	}
	report, err := read(ctx, "overview", 0)
	require.NoError(t, err)
	m := report.Data.(map[string]any)
	require.Equal(t, 3, m["sizes"].(map[string]int)[">20MB"])
	require.Equal(t, 1, m["unmatched_app"])
	require.Equal(t, 1, m["slow_users"])
	totals := m["large"].(uploadTotals)
	require.Equal(t, 3, totals.Requests)
	require.Equal(t, 1, totals.Success)
	require.Equal(t, 2, totals.Matched)
	require.Equal(t, 1, totals.Incomplete)
	require.Equal(t, 1, totals.Timed)
	restricted := scopedStatisticsServiceContext("accounts.diagnostics.read")
	_, err = read(restricted, "upstreams", 2)
	require.Equal(t, 404, infraerrors.Code(err))
	result, err := read(restricted, "upstreams", 1)
	require.NoError(t, err)
	data, err := json.Marshal(result)
	require.NoError(t, err)
	require.Contains(t, string(data), `"requests":1`)
	require.NotContains(t, string(data), "p50")
	single, err := read(ctx, "stages", 0)
	require.NoError(t, err)
	require.Empty(t, single.Data)
	single, err = svc.RequestDiagnostics(ctx, "overview", time.Unix(159, 0), time.Unix(161, 0), 0, false)
	require.NoError(t, err)
	require.True(t, single.Outside)
	latest, err := svc.RequestDiagnostics(context.Background(), "overview", time.Unix(1990, 0), time.Unix(2290, 0), 0, true)
	require.NoError(t, err)
	require.Equal(t, int64(1700), latest.Start)
	require.Equal(t, int64(2000), latest.End)
	require.NotContains(t, string(data), "body_read")
	for _, view := range []string{"body-sizes", "stages", "requests", "edges", "failures", "shapes", "users"} {
		report, err = read(context.Background(), view, 3)
		require.NoError(t, err, view)
		data, err = json.Marshal(report)
		require.NoError(t, err)
		require.NotContains(t, string(data), "secret")
		require.NotContains(t, string(data), "user_tag")
		if view == "users" {
			require.Contains(t, string(data), `"requests":1`)
		}
		if view == "requests" {
			require.NotContains(t, string(data), "0-1KB")
		}
	}
	_, err = db.Exec(`INSERT INTO large SELECT * FROM large WHERE status=200
		UNION ALL SELECT * FROM large WHERE status=200
		UNION ALL SELECT * FROM large WHERE status=200
		UNION ALL SELECT * FROM large WHERE status=200`)
	require.NoError(t, err)
	multi, err := read(restricted, "upstreams", 1)
	require.NoError(t, err)
	data, err = json.Marshal(multi)
	require.NoError(t, err)
	require.Contains(t, string(data), `"n":5`)
	require.NotContains(t, string(data), `"max"`)
	require.NotContains(t, string(data), `"p50":90`)
}
