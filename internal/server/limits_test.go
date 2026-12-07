package server

import (
	"context"
	"flag"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/go-kit/log"
	"github.com/gorilla/websocket"
	"github.com/grafana/dskit/user"
	"github.com/grafana/loki/v3/pkg/compactor/deletion"
	"github.com/grafana/loki/v3/pkg/compactor/deletion/deletionproto"
	"github.com/grafana/loki/v3/pkg/logproto"
	"github.com/grafana/loki/v3/pkg/logql"
	logqlmodel "github.com/grafana/loki/v3/pkg/logql/model"
	"github.com/grafana/loki/v3/pkg/validation"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/stretchr/testify/require"

	"github.com/bzed/runakefli/internal/chstore"
	"github.com/bzed/runakefli/internal/chstore/chtest"
	"github.com/bzed/runakefli/internal/config"
)

// noDeleteRequests is a DeleteRequestsClient that reports no pending deletes.
type noDeleteRequests struct{}

func (noDeleteRequests) GetAllDeleteRequestsForUser(context.Context, string, bool, *deletion.TimeRange) ([]deletionproto.DeleteRequest, error) {
	return nil, nil
}

func (noDeleteRequests) Stop() {}

// tenantLimits serves per-tenant limit overrides to validation.Overrides.
type tenantLimits map[string]*validation.Limits

func (f tenantLimits) TenantLimits(id string) *validation.Limits  { return f[id] }
func (f tenantLimits) AllByUserID() map[string]*validation.Limits { return f }

// testConfigForAPI returns a config for newAPI with the given query settings;
// the ClickHouse connection comes from chtest.New, not from the config.
func testConfigForAPI(multi bool) *config.Config {
	cfg := &config.Config{}
	cfg.AuthEnabled = true
	cfg.Query.Pushdown = "on"
	cfg.Query.Querier.MultiTenantQueriesEnabled = multi
	cfg.ClickHouse.MaxOpenConns = 100
	return cfg
}

// TestNewAPI_MultiTenantLookback checks that a multi-tenant query fans out
// with each tenant's own limits: tenant a's sub-query is clamped to its 1h
// max_query_lookback (its line from 2h ago drops out), tenant b's is not
// (lookback 0), so the answer carries only tenant b's line. The query runs on
// the engine the API was built with, not through the HTTP endpoint: the
// endpoint's checkQuery already clamps the whole request to the smallest
// positive per-tenant lookback, which would hide the querier-layer clamp
// this test is about. The ruler reaches the same wiring without checkQuery.
func TestNewAPI_MultiTenantLookback(t *testing.T) {
	conn, _ := chtest.New(t)
	var l validation.Limits
	l.RegisterFlags(flag.NewFlagSet("limits", flag.PanicOnError))
	aLimits := l
	require.NoError(t, aLimits.MaxQueryLookback.Set("1h"))
	o, err := validation.NewOverrides(l, tenantLimits{"a": &aLimits})
	require.NoError(t, err)

	a, _ := newAPI(testConfigForAPI(true), conn, nil, noDeleteRequests{}, o, log.NewNopLogger(), prometheus.NewRegistry())
	srv := httptest.NewServer(a.Router())
	t.Cleanup(srv.Close)

	// One line per tenant, 2h ago: outside tenant a's 1h lookback, inside
	// tenant b's unlimited one.
	now := time.Now()
	w := &chstore.Writer{Conn: conn}
	for _, tenant := range []string{"a", "b"} {
		require.NoError(t, w.Write(t.Context(), tenant, []logproto.Stream{{
			Labels:  `{app="x"}`,
			Entries: []logproto.Entry{{Timestamp: now.Add(-2 * time.Hour), Line: "from " + tenant}},
		}}))
	}

	// The engine's readStreams stops at the params' limit; 0 means no lines.
	p, err := logql.NewLiteralParams(`{app="x"}`, now.Add(-3*time.Hour), now, 0, 0, logproto.FORWARD, 100, nil, nil)
	require.NoError(t, err)
	ctx := user.InjectOrgID(t.Context(), "a|b")
	res, err := a.Queries.Query(ctx, p).Exec(ctx)
	require.NoError(t, err)
	streams, ok := res.Data.(logqlmodel.Streams)
	require.True(t, ok, "got %T", res.Data)
	var lines []string
	for _, s := range streams {
		for _, e := range s.Entries {
			lines = append(lines, e.Line)
		}
	}
	require.Contains(t, lines, "from b")
	require.NotContains(t, lines, "from a", "tenant a's line must be clamped away by its own lookback")
}

// TestNewAPI_TailOutlivesQueryTimeout checks that a tail keeps streaming past
// query_timeout: its live polls read the raw store querier without a deadline,
// so a line written after the timeout still arrives. (Loki's live path is the
// ingester, which has no query deadline; only the 1h history read at tail
// start runs under one.)
func TestNewAPI_TailOutlivesQueryTimeout(t *testing.T) {
	conn, _ := chtest.New(t)
	var l validation.Limits
	l.RegisterFlags(flag.NewFlagSet("limits", flag.PanicOnError))
	require.NoError(t, l.QueryTimeout.Set("1s"))
	o, err := validation.NewOverrides(l, nil)
	require.NoError(t, err)

	a, _ := newAPI(testConfigForAPI(false), conn, nil, noDeleteRequests{}, o, log.NewNopLogger(), prometheus.NewRegistry())
	srv := httptest.NewServer(a.Router())
	t.Cleanup(srv.Close)

	u := url.URL{Scheme: "ws", Host: srv.Listener.Addr().String(), Path: "/loki/api/v1/tail", RawQuery: url.Values{"query": {`{app="a"}`}}.Encode()}
	ws, resp, err := websocket.DefaultDialer.DialContext(t.Context(), u.String(), http.Header{"X-Scope-OrgID": {"t1"}})
	require.NoError(t, err)
	defer resp.Body.Close()
	defer ws.Close()

	// The tail's first live poll runs on a 1s ticker. Waiting past the 1s
	// query_timeout guarantees the tail is established and idle, so the line
	// below can only reach it through a live poll that outlives the timeout.
	time.Sleep(2 * time.Second)

	w := &chstore.Writer{Conn: conn}
	require.NoError(t, w.Write(t.Context(), "t1", []logproto.Stream{{
		Labels:  `{app="a"}`,
		Entries: []logproto.Entry{{Timestamp: time.Now(), Line: "late line"}},
	}}))

	var last string
	require.Eventually(t, func() bool {
		_ = ws.SetReadDeadline(time.Now().Add(5 * time.Second))
		_, msg, err := ws.ReadMessage()
		if err != nil {
			return false
		}
		last = string(msg)
		return strings.Contains(last, "late line")
	}, 30*time.Second, 100*time.Millisecond)
	require.Contains(t, last, "late line")
}
