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

	"github.com/Wei-Shaw/sub2api/internal/pkg/adminaccess"
	"github.com/stretchr/testify/require"
)

func TestOpsDiagnosticsNetwork(t *testing.T) {
	path := filepath.Join(t.TempDir(), "network.sqlite")
	db, err := sql.Open("sqlite", path)
	require.NoError(t, err)
	defer db.Close()
	_, err = db.Exec(`CREATE TABLE metadata(start,until,salt,parse_errors);
		INSERT INTO metadata VALUES (0,900,'test',0);
		CREATE TABLE large(at,edge,status,user_tag,account_tag,data);
		CREATE TABLE traffic(at,size,requests);
		CREATE TABLE uploads(at,edge,size,user_tag,event_tag,read_ms,kbps);
		CREATE TABLE network(at,event_tag,path,edge,size,status,protocol,rtt,rttvar,reuse);
		CREATE TABLE listener_tcp(at,peer,intervals,socket_intervals,data_out,retrans_out,data_in,ooo_in);
		INSERT INTO listener_tcp VALUES (240,'other',1,2,1,1,1,1),(300,'other',12,35,42,2,40,3),(600,'other',2,2,2,2,2,2);`)
	require.NoError(t, err)
	mac := hmac.New(sha256.New, []byte("test"))
	mac.Write([]byte("user:3"))
	user := mac.Sum(nil)
	add := func(at int, path, size string, owner []byte, speed, ms int) {
		_, err = db.Exec("INSERT INTO uploads VALUES (?,'',?,?,?, ?,?)", at, size, owner, at, ms, speed)
		require.NoError(t, err)
		_, err = db.Exec("INSERT INTO network VALUES (?,?,?,'',?,200,'HTTP/1.1','unknown','lt5','reused')", at, at, path, size)
		require.NoError(t, err)
	}
	for i := 0; i < 5; i++ {
		add(310+i, "direct", "10-20MB", user, 415+i, 30001+i)
	}
	add(15, "direct", "10-20MB", user, 1900, 5001)
	add(16, "direct", "10-20MB", []byte("peer"), 6500, 3010)
	add(320, "direct", "10-20MB", []byte("peer"), 3200, 3010)
	add(321, "proxy", "10-20MB", []byte("other"), 5510, 2500)
	add(322, "proxy", "10-20MB", user, 910, 14000)
	add(323, "direct", "1-5MB", user, 910, 2000)
	_, err = db.Exec("INSERT INTO network VALUES (330,330,'direct','','10-20MB',499,'HTTP/1.1','unknown','unknown','unknown')")
	require.NoError(t, err)
	read := func(ctx context.Context, view string) any {
		r, e := readDiagnostics(ctx, path, view, 300, 600, 3, false)
		require.NoError(t, e)
		return r.Data
	}
	ctx := context.Background()
	data := read(ctx, "users").(map[string]any)
	require.Equal(t, int64(15), data["network_since"])
	require.Equal(t, int64(15), data["previous_start"])
	profiles := data["network_profiles"].([]networkProfile)
	require.Len(t, profiles, 3)
	for _, p := range profiles {
		if p.Path == "direct" && p.Size == "10-20MB" {
			require.Equal(t, 5, p.Samples)
			require.Equal(t, 5, *p.BelowOneSamples)
			require.Equal(t, 3.2, *p.UserMedian)
			require.Equal(t, 1, p.PreviousSamples)
			require.Equal(t, 1.9, *p.PreviousSpeed)
			require.Equal(t, 30005.0, *p.P95ReadMS)
		} else {
			require.Nil(t, p.PreviousSpeed)
		}
	}
	overview := read(ctx, "overview").(map[string]any)
	require.Equal(t, []listenerCounters{{"other", 1, 12, 35, 42, 2, 40, 3}}, overview["listener_tcp"])
	groups := overview["network"].([]*networkDistribution)
	require.Len(t, groups, 3)
	require.Equal(t, 1, groups[1].Non200)
	require.Equal(t, 1, groups[1].Variation["unknown"])
	require.Equal(t, 6, groups[1].Reuse["reused"])
	limited := func(perms ...string) context.Context {
		return adminaccess.WithPrincipal(ctx, &adminaccess.Principal{Policy: adminaccess.Policy{GlobalPermissions: perms}})
	}
	users := limited("ops.diagnostics.users.read")
	require.NotContains(t, read(users, "users"), "network_profiles")
	both := limited("ops.diagnostics.users.read", "ops.diagnostics.edges.read")
	safe := read(both, "users").(map[string]any)
	short := safe["network_profiles"].([]networkProfile)
	require.Len(t, short, 1)
	require.Equal(t, 0.4, *short[0].Speed)
	require.Equal(t, 30000.0, *short[0].P95ReadMS)
	require.Nil(t, short[0].UserMedian)
	require.Nil(t, short[0].PreviousSpeed)
	require.Nil(t, short[0].BelowOneSamples)
	require.NotContains(t, safe, "previous_start")
	require.NotContains(t, safe, "network_since")
	require.Empty(t, read(both, "edges"))
	require.NotContains(t, read(both, "overview"), "listener_tcp")
	_, err = db.Exec(`ALTER TABLE large ADD COLUMN event_tag;
		CREATE TABLE upload_links(at,event_tag,connection_tag,exit_tag,detail);
		INSERT INTO upload_links SELECT at,event_tag,'secret-connection','secret-exit',
			'{"coverage":"sampled","stalls":[{"offset_ms":3200,"tcp":{"queue_max":42}}],"payload":"secret"}'
			FROM network WHERE at BETWEEN 310 AND 314 OR at=320;
		UPDATE upload_links SET exit_tag='other-exit', connection_tag='other-connection' WHERE at=314;
		INSERT INTO large(at,edge,status,event_tag) VALUES (310,'',200,310);`)
	require.NoError(t, err)
	full := read(ctx, "users").(map[string]any)
	exits := full["exit_profiles"].([]*exitProfile)
	require.Len(t, exits, 2)
	require.Equal(t, 4, exits[1].Stalled)
	require.Equal(t, 1, exits[1].Connections)
	require.Equal(t, 4, exits[1].TCPSampled)
	require.InDelta(t, 0.4165, *exits[1].Speed, 0.00001)
	reads := full["connection_reads"].([]connectionRead)
	require.Len(t, reads, 5)
	require.NotEqual(t, reads[0].Connection, reads[1].Connection)
	require.NotContains(t, read(both, "users"), "exit_profiles")
	require.NotContains(t, read(both, "users"), "connection_reads")
	detail := read(ctx, "requests").([]map[string]any)[0]
	require.Equal(t, int64(42), detail["upload_link"].(uploadObservation).Stalls[0].TCP.QueueMax)
	require.NotContains(t, read(limited("ops.diagnostics.details.read"), "requests").([]map[string]any)[0], "upload_link")
	encoded, err := json.Marshal([]any{full, detail})
	require.NoError(t, err)
	require.NotContains(t, string(encoded), "secret")
}
