//go:build unit

package service

import (
	"context"
	"database/sql"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestOpsDiagnosticsObservationGroups(t *testing.T) {
	ctx := context.Background()
	db, err := sql.Open("sqlite", ":memory:")
	require.NoError(t, err)
	defer db.Close()
	c, err := db.Conn(ctx)
	require.NoError(t, err)
	defer c.Close()
	result := DiagnosticsResult{Start: 1, End: 5, Data: map[string]any{}}
	require.NoError(t, addObservations(ctx, c, &result))
	_, err = c.ExecContext(ctx, `
 CREATE TABLE observations(at,event_tag,cdn,node,visitor_http,visitor_tls,edge_tag,large,session_tag,bytes,delta,tool_bytes,tool_delta,repeated,cache_bp,previous_bp,account_changed,model_changed,route_changed,tools_changed,response_model_changed);
 CREATE TABLE visitor_export(edge_tag,protocol,tls);
 CREATE TABLE network(event_tag,at,protocol,status);
 CREATE TABLE uploads(event_tag,at,user_tag,read_ms);
 INSERT INTO observations VALUES(2,1,'dooki','aabbccdd','unknown','unknown','x',1,'t',100,20,80,10,70,300,9500,0,0,0,1,1);
 INSERT INTO network VALUES(1,2,'HTTP/2.0',200);
 INSERT INTO visitor_export VALUES('x','HTTP/1.1','TLSv1.3');
 INSERT INTO uploads VALUES(1,2,'u',30000);`)
	require.NoError(t, err)
	require.NoError(t, addObservations(ctx, c, &result))
	group := result.Observations[0]
	require.Equal(t, "HTTP/1.1", group.HTTP)
	require.Equal(t, "HTTP/2.0", group.Origin)
	require.Equal(t, 70.0, *group.Repeated)
	require.Equal(t, 1, group.Slow)
	require.Equal(t, 1, group.Drops)
	require.Equal(t, 1, group.Tools)
	require.Equal(t, 1, group.ResponseModel)
}
