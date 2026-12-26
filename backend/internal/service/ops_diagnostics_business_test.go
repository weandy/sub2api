//go:build unit

package service

import (
	"context"
	"database/sql"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestOpsDiagnosticsBusinessViewsAndCDNs(t *testing.T) {
	path := filepath.Join(t.TempDir(), "diag.sqlite")
	db, err := sql.Open("sqlite", path)
	require.NoError(t, err)
	defer db.Close()
	_, err = db.Exec(`
        CREATE TABLE metadata(start,until,salt,parse_errors);
        INSERT INTO metadata VALUES(0,200000,'salt',0);
        CREATE TABLE probes(at,event_tag,size,large);
        INSERT INTO probes VALUES(12,3,'10-20MB',1);
        CREATE TABLE traffic(at,size,requests);
        INSERT INTO traffic VALUES(12,'10-20MB',2);
        CREATE TABLE large(at,event_tag,edge,status,user_tag,account_tag,data,speed_band);
        INSERT INTO large VALUES(12,3,'',400,NULL,NULL,NULL,NULL),(12,2,'',200,'a',NULL,'{"complete":true,"wait_header":222}',NULL);
        CREATE TABLE transfers(at,event_tag,body_bytes,phases);
        CREATE TABLE observations(at,event_tag,cdn);
        CREATE TABLE uploads(at,event_tag,user_tag,read_ms);
        CREATE TABLE lifecycle(at,event_tag,status,app_status,data);
        CREATE TABLE network(at,event_tag);
        CREATE TABLE workloads(at,event_tag);
        INSERT INTO uploads VALUES(10,1,'a',200),(12,2,'a',100),(12,3,'a',1),(13,4,'a',2),
            (12,5,'b',1),(14,6,'a',1),(15,7,'a',1),(100000,8,'a',1),(14,9,'a',1);
        INSERT INTO observations SELECT at,event_tag,CASE WHEN event_tag IN (1,3,5,7,8) THEN 'cloudflare'
            WHEN event_tag=9 THEN 'unknown' ELSE 'dooki' END FROM uploads;
        INSERT INTO transfers SELECT at,event_tag,CASE event_tag WHEN 7 THEN 10000000 ELSE 10000000+event_tag END,
            '{"wait_byte":220,"header_read":2}' FROM uploads;
        INSERT INTO lifecycle SELECT at,event_tag,200,200,'{"terminal_state":"completed","first_visible_output":400}' FROM uploads;
        INSERT INTO network SELECT at,event_tag FROM uploads;
        INSERT INTO workloads SELECT at,event_tag FROM uploads;`)
	require.NoError(t, err)
	ctx := context.Background()
	result, err := readDiagnostics(ctx, path, "requests", 0, 200000, 0, false)
	require.NoError(t, err)
	require.Len(t, result.Data, 1)
	result, err = readDiagnostics(ctx, path, "stages", 0, 200000, 0, false)
	require.NoError(t, err)
	require.Equal(t, int64(220), result.Data.(map[string]map[string]int64)["wait_byte"]["p50"])
	result, err = readDiagnostics(ctx, path, "body-sizes", 0, 200000, 0, false)
	require.NoError(t, err)
	require.Equal(t, 1, result.Data.(map[string]int)["10-20MB"])
	conn, err := db.Conn(ctx)
	require.NoError(t, err)
	defer conn.Close()
	ok, err := businessViews(ctx, conn)
	require.NoError(t, err)
	require.True(t, ok)
	for _, table := range []string{"network", "workloads", "uploads", "lifecycle"} {
		var n int
		require.NoError(t, conn.QueryRowContext(ctx, "SELECT count(*) FROM "+table).Scan(&n))
		require.Equal(t, 8, n)
	}
	pairs, err := compareCDNs(ctx, conn, 0, 200000)
	require.NoError(t, err)
	require.Equal(t, 1, pairs[0].Pairs)
	require.Equal(t, 1, pairs[0].Users)
	require.Equal(t, 1, pairs[0].VisiblePairs)
	require.Equal(t, -50.0, *pairs[0].DeltaPct)
	require.Zero(t, pairs[1].Pairs)
	require.Nil(t, pairs[1].DeltaPct)
}
