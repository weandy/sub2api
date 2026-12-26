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
    INSERT INTO metadata VALUES(0,2000,'test',0);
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
	for _, view := range []string{"edges", "shapes", "requests", "users", "upstreams", "sources", "user-sources"} {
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
	require.Nil(t, totals.Upload)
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

func TestOpsDiagnosticsAllSizes(t *testing.T) {
	path := filepath.Join(t.TempDir(), "profiles.sqlite")
	db, err := sql.Open("sqlite", path)
	require.NoError(t, err)
	defer db.Close()
	_, err = db.Exec(`
		CREATE TABLE metadata(start,until,salt,parse_errors);
		INSERT INTO metadata VALUES(0,900,'test',0);
		CREATE TABLE traffic(at,size,requests);
		CREATE TABLE large(at,edge,status,user_tag,account_tag,data);
		CREATE TABLE uploads(at,edge,size,user_tag,read_ms,kbps);
		CREATE TABLE upload_window(since,compact_since);
		INSERT INTO upload_window VALUES(0,60);
		INSERT INTO uploads VALUES
		 (10,'HKG','1-5MB','peer1',500,4000),
		 (11,'HKG','1-5MB','peer1',600,4000),
		 (12,'HKG','1-5MB','peer1',700,4000),
		 (13,'HKG','1-5MB','peer2',1000,2000),
		 (14,'LAX','1-5MB','peer3',1200,1500),
		 (300,'HKG','1-5MB','outside',1500,900);`)
	require.NoError(t, err)
	h := hmac.New(sha256.New, []byte("test"))
	h.Write([]byte("user:3"))
	for i := 0; i < 5; i++ {
		_, err = db.Exec("INSERT INTO uploads VALUES(20,'HKG','1-5MB',?,5010,?)", h.Sum(nil), 411+i)
		require.NoError(t, err)
	}
	_, err = db.Exec("INSERT INTO uploads VALUES(21,'HKG','1-5MB',?,0,NULL),(22,'HKG','1-5MB',?,NULL,NULL)", h.Sum(nil), h.Sum(nil))
	require.NoError(t, err)
	read := func(ctx context.Context, view string) any {
		report, err := readDiagnostics(ctx, path, view, 0, 300, 3, false)
		require.NoError(t, err)
		raw, err := json.Marshal(report)
		require.NoError(t, err)
		require.NotContains(t, string(raw), "peer1")
		return report.Data
	}
	ctx := context.Background()
	coverage := read(ctx, "overview").(map[string]any)["upload_coverage"]
	require.Equal(t, map[string]int{"linked": 12, "measured": 10, "users": 4, "measured_users": 4, "since": 0, "compact_since": 60}, coverage)
	profiles := read(ctx, "users").(map[string]any)["profiles"].([]uploadProfile)
	require.Len(t, profiles, 1)
	p := profiles[0]
	require.Equal(t, 7, p.Success)
	require.Equal(t, 1, p.ZeroMS)
	require.Equal(t, 5, p.Samples)
	require.Equal(t, 0.413, *p.Speed)
	require.Equal(t, 2, p.ComparedUsers)
	require.Equal(t, 3.0, *p.UserMedian)
	edge := read(ctx, "edges").(map[string]*uploadTotals)["HKG"]
	require.Zero(t, edge.Requests)
	require.Equal(t, 2.0, *edge.Profiles[0].UserMedian)
	require.Equal(t, 1, edge.Profiles[0].BelowOne)
	restricted := adminaccess.WithPrincipal(ctx, &adminaccess.Principal{Policy: adminaccess.Policy{GlobalPermissions: []string{"ops.diagnostics.users.read"}}})
	limited := read(restricted, "users").(map[string]any)["profiles"].([]uploadProfile)[0]
	require.Empty(t, limited.Edge)
	require.Nil(t, limited.UserMedian)
	require.Equal(t, 0.4, *limited.Speed)
	require.Equal(t, 5000.0, *limited.ReadMS)
	require.Empty(t, read(restricted, "edges"))
	_, err = db.Exec("DROP TABLE upload_window")
	require.NoError(t, err)
	require.NotEmpty(t, read(ctx, "users").(map[string]any)["profiles"])
	for _, change := range []string{"size='unknown'", "size='1-5MB',edge=''"} {
		_, err = db.Exec("UPDATE uploads SET " + change)
		require.NoError(t, err)
		profile := read(ctx, "users").(map[string]any)["profiles"].([]uploadProfile)[0]
		require.NotNil(t, profile.Speed)
		require.Nil(t, profile.UserMedian)
		require.Zero(t, profile.ComparedUsers)
		for _, node := range read(ctx, "edges").(map[string]*uploadTotals) {
			require.Nil(t, node.Profiles[0].UserMedian)
		}
	}
	_, err = db.Exec("UPDATE metadata SET start=61,until=580")
	require.NoError(t, err)
	clipped, err := readDiagnostics(restricted, path, "users", 0, 600, 3, false)
	require.NoError(t, err)
	require.True(t, clipped.Outside)
	require.Empty(t, clipped.Data.(map[string]any)["profiles"])
}

func TestOpsDiagnosticsUploadDistribution(t *testing.T) {
	path := filepath.Join(t.TempDir(), "snapshot.sqlite")
	db, err := sql.Open("sqlite", path)
	require.NoError(t, err)
	defer db.Close()
	_, err = db.Exec(`
		CREATE TABLE metadata(start,until,salt,parse_errors);
		INSERT INTO metadata VALUES(0,900,'test',0);
		CREATE TABLE traffic(at,size,requests);
		CREATE TABLE large(at,edge,status,user_tag,account_tag,data,speed_band);
		INSERT INTO large VALUES
		  (10,'HKG',200,'alpha',NULL,'{"complete":true,"body_read":25000}',0),
		  (20,'HKG',200,'alpha',NULL,'{"complete":true,"body_read":60000}',0),
		  (30,'HKG',200,'beta',NULL,'{"complete":true,"body_read":22000}',1),
		  (40,'HKG',200,NULL,NULL,'{"complete":true,"body_read":22000}',1),
		  (50,'HKG',200,'gamma',NULL,'{"complete":true,"body_read":15000}',1),
		  (60,'LAX',200,'alpha',NULL,'{"complete":true,"body_read":80000}',0),
		  (70,'LAX',200,'delta',NULL,'{"complete":true,"body_read":15000}',1),
		  (80,'LAX',200,'beta',NULL,'{"complete":true,"body_read":8000}',2),
		  (90,'LAX',200,NULL,NULL,'{"complete":true,"body_read":5000}',3),
		  (100,'LAX',200,'epsilon',NULL,'{"complete":true,"body_read":1000}',4),
		  (110,'LAX',200,'legacy',NULL,'{"complete":true,"body_read":90000}',NULL),
		  (120,'LAX',499,'legacy',NULL,'{"complete":true,"body_read":20000}',0),
		  (130,'LAX',200,'legacy',NULL,'{"complete":false,"body_read":20000}',0),
		  (140,'LAX',200,NULL,NULL,'{"complete":true,"body_read":0}',0),
		  (150,'LAX',200,NULL,NULL,'{"complete":true,"body_read":1000}',5),
		  (160,NULL,NULL,NULL,NULL,NULL,NULL),
		  (170,'SJC',200,'alpha',NULL,NULL,NULL),
		  (300,'SJC',200,'alpha',NULL,'{"complete":true,"body_read":25000}',0);`)
	require.NoError(t, err)
	read := func(ctx context.Context, view string) *DiagnosticsResult {
		report, err := readDiagnostics(ctx, path, view, 0, 300, 0, false)
		require.NoError(t, err)
		raw, err := json.Marshal(report)
		require.NoError(t, err)
		require.NotContains(t, string(raw), "alpha")
		require.NotContains(t, string(raw), "speed_band")
		return report
	}
	ctx := context.Background()
	overview := read(ctx, "overview").Data.(map[string]any)
	dist := overview["large"].(uploadTotals).Upload
	require.Equal(t, 10, dist.Samples)
	require.Equal(t, [5]int{3, 4, 1, 1, 1}, dist.Bands)
	require.Equal(t, 6, dist.MatchedUsers)
	require.Equal(t, 5, dist.SpeedUsers)
	require.Equal(t, uploadCohort{Requests: 7, Tagged: 6, Users: 4, Top1: 3, Top3: 5}, dist.Slow)
	require.Equal(t, uploadCohort{Requests: 3, Tagged: 3, Users: 1, Top1: 3, Top3: 3}, dist.VerySlow)
	require.Equal(t, uploadCohort{Requests: 3, Tagged: 3, Users: 2, Top1: 2, Top3: 3}, dist.Long)
	require.Equal(t, 2, overview["slow_users"])
	edges := read(ctx, "edges").Data.(map[string]*uploadTotals)
	require.Equal(t, 3, edges["HKG"].Upload.SpeedUsers)
	require.Equal(t, 4, edges["LAX"].Upload.SpeedUsers)
	require.Equal(t, 2, edges["LAX"].Upload.Slow.Users)
	require.Equal(t, 1, edges["SJC"].Upload.MatchedUsers)
	require.Zero(t, edges["SJC"].Upload.Samples)
	restricted := adminaccess.WithPrincipal(ctx, &adminaccess.Principal{Policy: adminaccess.Policy{GlobalPermissions: []string{"ops.diagnostics.edges.read"}}})
	limited := read(restricted, "edges").Data.(map[string]*uploadTotals)
	require.Nil(t, limited["SJC"].Upload)
	require.NotNil(t, limited["LAX"].Upload)
	redacted, err := json.Marshal(limited)
	require.NoError(t, err)
	require.NotContains(t, string(redacted), "top1")
	require.NotContains(t, string(redacted), "top3")
	var cohort uploadCohort
	for _, id := range []string{"a", "a", "b", "c", "d", "e"} {
		cohort.add([]byte(id))
	}
	cohort.finish(true)
	require.Equal(t, 2, cohort.Top1)
	require.Equal(t, 4, cohort.Top3)
}

func TestOpsDiagnosticsLifecycle(t *testing.T) {
	ctx := context.Background()
	db, err := sql.Open("sqlite", ":memory:")
	require.NoError(t, err)
	defer db.Close()
	conn, err := db.Conn(ctx)
	require.NoError(t, err)
	defer conn.Close()
	_, err = conn.ExecContext(ctx, `CREATE TABLE lifecycle(at,status,app_status,data);
    INSERT INTO lifecycle VALUES (10,499,200,'{"terminal_state":"eof","total":9900,"disconnect_stage":"body_eof"}'),
    (15,200,200,'{"terminal_state":"completed","first_content_flush":0,"total":104}'),
    (20,200,200,'{"terminal_state":"untrusted","total":9999}');`)
	require.NoError(t, err)
	data := map[string]any{}
	result := DiagnosticsResult{Start: 10, End: 20, Data: data}
	require.NoError(t, addLifecycle(ctx, conn, &result, true))
	require.Empty(t, data)
	require.NoError(t, addLifecycle(ctx, conn, &result, false))
	summary := data["lifecycle"].(map[string]any)
	require.Equal(t, 2, summary["matched"])
	require.Equal(t, map[string]int{"completed": 1, "eof": 1}, summary["terminal_states"])
	stages := summary["http_200_stages"].(map[string]map[string]int64)
	require.Equal(t, int64(104), stages["total"]["max"])
	require.Equal(t, int64(1), stages["first_content_flush"]["n"])
}

func TestPrivateAccessLog(t *testing.T) {
	root := t.TempDir()
	t.Setenv("DATA_DIR", root)
	db, err := sql.Open("sqlite", filepath.Join(root, "responses-access.sqlite"))
	require.NoError(t, err)
	defer db.Close()
	_, err = db.Exec(`CREATE TABLE metadata(start,until,salt,parse_errors);
 INSERT INTO metadata VALUES(0,3600,'salt',0);
 CREATE TABLE publication(generation); INSERT INTO publication VALUES(1);
 CREATE TABLE log_identity(epoch); INSERT INTO log_identity VALUES('0123456789abcdef0123456789abcdef');
 CREATE TABLE entries(id INTEGER PRIMARY KEY,at,host,cdn,client_ip,country,province,city,isp,asn,automation,size,status,read_ms,visible_ms);
 WITH RECURSIVE seq(n) AS (SELECT 1 UNION ALL SELECT n+1 FROM seq WHERE n<51)
 INSERT INTO entries SELECT n,1200,'api.example','cloudflare','192.0.2.1','CN','GD','SZ','ISP',1,0,'>10MB',200,1100,NULL FROM seq;
 INSERT INTO entries VALUES(52,1400,'ai.example','dooki','','','','','',0,1,'unknown',499,NULL,NULL);`)
	require.NoError(t, err)
	s := &OpsService{}
	_, err = db.Exec("ATTACH DATABASE ? AS live", filepath.Join(root, "responses-sources.sqlite"))
	require.NoError(t, err)
	_, err = db.Exec("CREATE TABLE live.publication(generation); INSERT INTO live.publication VALUES(1)")
	require.NoError(t, err)
	read := func(perm string, f AccessFilter) (*DiagnosticsResult, error) {
		ctx := adminaccess.WithPrincipal(context.Background(), &adminaccess.Principal{Policy: adminaccess.Policy{GlobalPermissions: []string{perm}}})
		return s.RequestDiagnostics(ctx, "access-log", time.Unix(0, 0), time.Unix(3600, 0), 0, false, f)
	}
	filter := AccessFilter{Host: "api.example", Origin: "cloudflare", Traffic: "business", Size: ">10MB"}
	_, err = read("ops.diagnostics.sources.read", filter)
	require.Equal(t, 403, infraerrors.Code(err))
	const access = "ops.diagnostics.access.read"
	result, err := read(access, filter)
	require.NoError(t, err)
	require.Equal(t, []string{"ai.example", "api.example"}, result.Hosts)
	page := result.Data.(*accessPage)
	require.Len(t, page.Entries, 50)
	require.Equal(t, "192.0.2.1", page.Entries[0].IP)
	filter.Before = page.Next
	_, err = db.Exec("UPDATE metadata SET until=6600")
	require.NoError(t, err)
	result, err = read(access, filter)
	require.NoError(t, err)
	page = result.Data.(*accessPage)
	require.Len(t, page.Entries, 1)
	require.Equal(t, int64(1), page.Entries[0].ID)
	result, err = read(access, AccessFilter{Origin: "unknown", Traffic: "automation"})
	require.NoError(t, err)
	page = result.Data.(*accessPage)
	require.Len(t, page.Entries, 1)
	require.Empty(t, page.Entries[0].IP)
	require.Nil(t, page.Entries[0].ReadMS)
	ctx := adminaccess.WithPrincipal(context.Background(), &adminaccess.Principal{Policy: adminaccess.Policy{GlobalPermissions: []string{access}}})
	short, err := s.RequestDiagnostics(ctx, "access-log", time.Unix(1399, 0), time.Unix(1401, 0), 0, false)
	require.NoError(t, err)
	require.Equal(t, []string{"ai.example"}, short.Hosts)
	require.Len(t, short.Data.(*accessPage).Entries, 1)
	_, err = s.RequestDiagnostics(ctx, "access-log", time.Unix(1399, 0), time.Unix(1401, 0), 0, false, filter)
	require.Equal(t, 409, infraerrors.Code(err))
	_, err = db.Exec("UPDATE log_identity SET epoch='abcdef0123456789abcdef0123456789'")
	require.NoError(t, err)
	_, err = read(access, filter)
	require.Equal(t, 409, infraerrors.Code(err))
	_, err = db.Exec("UPDATE log_identity SET epoch='0123456789abcdef0123456789abcdef'; DELETE FROM entries WHERE id=2")
	require.NoError(t, err)
	_, err = read(access, filter)
	require.Equal(t, 409, infraerrors.Code(err))
	_, err = db.Exec(`ALTER TABLE entries ADD category TEXT DEFAULT 'ai';
 ALTER TABLE entries ADD path TEXT DEFAULT '/v1/chat/completions';
 ALTER TABLE entries ADD method TEXT DEFAULT 'POST';
 ALTER TABLE entries ADD duration_ms INTEGER DEFAULT 200;
 ALTER TABLE entries ADD received INTEGER DEFAULT 123;
 ALTER TABLE entries ADD sent INTEGER DEFAULT 321;
 ALTER TABLE entries ADD user_id INTEGER DEFAULT 23;
 UPDATE entries SET category='system',user_id=NULL WHERE automation=1;
 UPDATE entries SET category='admin',user_id=42 WHERE id=1;`)
	require.NoError(t, err)
	result, err = read(access, AccessFilter{IP: "192.0.2.1"})
	require.NoError(t, err)
	page = result.Data.(*accessPage)
	require.False(t, page.CanViewUsers)
	require.Nil(t, page.Entries[0].UserID)
	require.Zero(t, page.UniqueUsers)
	_, err = read(access, AccessFilter{UserID: 23})
	require.Equal(t, 403, infraerrors.Code(err))
	linked := adminaccess.WithPrincipal(context.Background(), &adminaccess.Principal{Policy: adminaccess.Policy{GlobalPermissions: []string{access, "ops.diagnostics.access.users"}}})
	find := func(f AccessFilter) *accessPage {
		res, err := s.RequestDiagnostics(linked, "access-log", time.Unix(0, 0), time.Unix(3600, 0), 0, false, f)
		require.NoError(t, err)
		return res.Data.(*accessPage)
	}
	page = find(AccessFilter{IP: "192.0.2.1", Region: "gd", ISP: "isp", ASN: 1, Status: "2xx", Path: "/v1/chat/"})
	require.True(t, page.CanViewUsers)
	require.EqualValues(t, 50, page.Total)
	require.EqualValues(t, 2, page.UniqueUsers)
	require.EqualValues(t, 1, page.UniqueIPs)
	require.EqualValues(t, 23, *page.Entries[0].UserID)
	require.EqualValues(t, 49, find(AccessFilter{Traffic: "business", Status: "200", UserID: 23}).Total)
	require.EqualValues(t, 1, find(AccessFilter{Traffic: "admin"}).Total)
	require.Zero(t, find(AccessFilter{Path: "/v1/messages"}).Total)
	require.Zero(t, find(AccessFilter{IP: "192.0.2.2"}).Total)
	require.Zero(t, find(AccessFilter{ISP: "%"}).Total)
	_, err = db.Exec("UPDATE live.publication SET generation=2")
	require.NoError(t, err)
	_, err = read(access, AccessFilter{})
	require.Equal(t, 503, infraerrors.Code(err))
}

func TestOpsAccessSources(t *testing.T) {
	root := t.TempDir()
	t.Setenv("DATA_DIR", root)
	db, err := sql.Open("sqlite", filepath.Join(root, "responses-sources.sqlite"))
	require.NoError(t, err)
	defer db.Close()
	mac := hmac.New(sha256.New, []byte("salt"))
	mac.Write([]byte("user:7"))
	_, err = db.Exec(`
 CREATE TABLE metadata(start,until,salt,parse_errors);
 INSERT INTO metadata VALUES(0,3600,'salt',0);
 CREATE TABLE sources(at,host,cdn,edge,peer_country,source,user_tag,exit_tag,country,province,city,isp,asn,kind,version,automation,size,status,read_ms,kbps,visible_ms,received,sent,session_tag);
 INSERT INTO sources VALUES(1200,'api.example','cloudflare','HKG','HK','verified',?1,'FIRST','CN','','','ISP',1,'carrier',4,0,'>10MB',200,31000,420,36000,12000000,78,'same'),
 (1400,'ai.example','dooki','','JP','verified',?1,'SECOND','CN','','','ISP',1,'carrier',4,0,'>10MB',200,3000,4000,11000,12000000,78,'same'),
 (1500,'ai.example','dooki','','JP','verified',null,'SECOND','CN','','','ISP',1,'carrier',4,0,'>10MB',499,null,null,null,1000000,0,null);`, mac.Sum(nil))
	require.NoError(t, err)
	s := &OpsService{}
	read := func(ctx context.Context, view string, target int64) (*DiagnosticsResult, error) {
		return s.RequestDiagnostics(ctx, view, time.Unix(0, 0), time.Unix(3600, 0), target, false)
	}
	result, err := read(context.Background(), "user-sources", 7)
	require.NoError(t, err)
	report := result.Data.(*sourceReport)
	require.Equal(t, 2, report.Requests)
	require.Equal(t, 1, report.Switches)
	_, err = db.Exec("INSERT INTO sources SELECT * FROM sources WHERE at=1200; UPDATE sources SET source='historical',host='old.example' WHERE rowid=4")
	require.NoError(t, err)
	_, err = db.Exec(`UPDATE sources SET host='other.example' WHERE at=1500;
 INSERT INTO sources SELECT * FROM sources WHERE at=1400;
 UPDATE sources SET host='later.example',at=3600 WHERE rowid=5`)
	require.NoError(t, err)
	one, err := s.RequestDiagnostics(context.Background(), "user-sources", time.Unix(0, 0), time.Unix(3600, 0), 7, false, AccessFilter{Host: "ai.example"})
	require.NoError(t, err)
	require.Equal(t, 1, one.Data.(*sourceReport).Requests)
	require.Zero(t, one.Data.(*sourceReport).Switches)
	require.Equal(t, []string{"ai.example", "api.example"}, one.Hosts)
	require.NotEmpty(t, report.Groups[0].Exit)
	require.NotEqual(t, "SECOND", report.Groups[0].Exit)
	require.Equal(t, 1, report.Groups[1].Slow)
	_, err = db.Exec("UPDATE sources SET session_tag='independent' WHERE at=1200")
	require.NoError(t, err)
	separate, err := read(context.Background(), "user-sources", 7)
	require.NoError(t, err)
	require.Zero(t, separate.Data.(*sourceReport).Switches)
	_, err = db.Exec("UPDATE sources SET session_tag='same', at=1400 WHERE at=1200")
	require.NoError(t, err)
	concurrent, err := read(context.Background(), "user-sources", 7)
	require.NoError(t, err)
	require.Zero(t, concurrent.Data.(*sourceReport).Switches)
	key := adminaccess.WithPrincipal(context.Background(), &adminaccess.Principal{Policy: adminaccess.Policy{GlobalPermissions: []string{"ops.diagnostics.sources.read"}}})
	_, err = read(key, "user-sources", 7)
	require.Equal(t, 403, infraerrors.Code(err))
	combined := adminaccess.WithPrincipal(context.Background(), &adminaccess.Principal{Policy: adminaccess.Policy{GlobalPermissions: []string{"ops.diagnostics.access.read", "ops.diagnostics.exits.read"}}})
	usersAndAccess := adminaccess.WithPrincipal(context.Background(), &adminaccess.Principal{Policy: adminaccess.Policy{GlobalPermissions: []string{"ops.diagnostics.access.read", "ops.diagnostics.users.read"}}})
	_, err = read(usersAndAccess, "users", 7)
	require.Equal(t, 403, infraerrors.Code(err))
	_, err = read(combined, "user-sources", 7)
	require.Equal(t, 403, infraerrors.Code(err))
	result, err = read(key, "sources", 0)
	require.NoError(t, err)
	report = result.Data.(*sourceReport)
	require.Equal(t, 3, report.Requests)
	require.Empty(t, report.Groups[0].Exit)
	require.Empty(t, report.Groups[0].Metrics)
}
