package deletes_test

import (
	"bytes"
	"context"
	"flag"
	"fmt"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/ClickHouse/clickhouse-go/v2/lib/driver"
	"github.com/go-kit/log"
	"github.com/grafana/dskit/user"
	"github.com/grafana/loki/v3/pkg/compactor/deletion/deletionproto"
	"github.com/grafana/loki/v3/pkg/logproto"
	"github.com/grafana/loki/v3/pkg/logql"
	logqlmodel "github.com/grafana/loki/v3/pkg/logql/model"
	"github.com/grafana/loki/v3/pkg/validation"
	"github.com/prometheus/common/model"
	"github.com/stretchr/testify/require"

	"github.com/bzed/runakefli/internal/chstore"
	"github.com/bzed/runakefli/internal/chstore/chtest"
	"github.com/bzed/runakefli/internal/deletes"
)

// newProcessor builds a Processor over a fresh database with a fixed clock.
// now controls the "current time" for the cancel-period check; created is the
// time requests are created at (so ProcessDue only acts on requests old enough).
// mode is the tenant's deletion_mode.
func newProcessor(t *testing.T, mode string, cancelPeriod, interval time.Duration, now, created time.Time) (*deletes.Processor, *deletes.Store, driver.Conn, string) {
	conn, db := chtest.New(t)
	p, store, _ := buildProcessor(conn, db, mode, cancelPeriod, interval, now, created)
	return p, store, conn, db
}

// buildProcessor wires a Processor over an existing conn+db (so a test can
// swap conn for a fault-injecting wrapper).
func buildProcessor(conn driver.Conn, db, mode string, cancelPeriod, interval time.Duration, now, created time.Time) (*deletes.Processor, *deletes.Store, driver.Conn) {
	store := &deletes.Store{Conn: conn, Now: func() time.Time { return created }}
	p := &deletes.Processor{
		Store: store, Conn: conn, DB: db, Topo: chtest.Topology(),
		Limits:       modeLimits{"t1": mode},
		CancelPeriod: cancelPeriod, Interval: interval, Logger: log.NewNopLogger(),
		Now: func() time.Time { return now },
	}
	return p, store, conn
}

// failConn wraps a driver.Conn and makes Query fail exactly once, to simulate
// a transient ClickHouse failure mid-scan.
type failConn struct {
	driver.Conn
	once bool
}

func (f *failConn) Query(ctx context.Context, q string, args ...any) (driver.Rows, error) {
	if !f.once {
		f.once = true
		return nil, context.DeadlineExceeded
	}
	return f.Conn.Query(ctx, q, args...)
}

// contains reports whether v is in s.
func contains(s []string, v string) (int, bool) {
	for i, x := range s {
		if x == v {
			return i, true
		}
	}
	return -1, false
}

// lines returns the sorted distinct lines of a tenant's logs table.
func lines(t *testing.T, conn driver.Conn, tenant string) []string {
	t.Helper()
	rows, err := conn.Query(context.Background(), "SELECT DISTINCT line FROM logs WHERE tenant = ? ORDER BY line", tenant)
	require.NoError(t, err)
	var out []string
	for rows.Next() {
		var l string
		_ = rows.Scan(&l)
		out = append(out, l)
	}
	require.NoError(t, rows.Err())
	return out
}

// queryTimeLines is what a querier with Deletes: store sees (the authoritative
// "surviving" set that physical deletion must match).
func queryTimeLines(t *testing.T, conn driver.Conn, store *deletes.Store, q string, start, end time.Time) []string {
	t.Helper()
	var l validation.Limits
	l.RegisterFlags(flag.NewFlagSet("t", flag.PanicOnError))
	o, err := validation.NewOverrides(l, nil)
	require.NoError(t, err)
	ng := logql.NewEngine(logql.EngineOpts{}, &chstore.Querier{Conn: conn, Deletes: store}, o, log.NewNopLogger())
	p, err := logql.NewLiteralParams(q, start, end, 0, 0, logproto.FORWARD, 1000, nil, nil)
	require.NoError(t, err)
	res, err := ng.Query(p).Exec(user.InjectOrgID(context.Background(), "t1"))
	require.NoError(t, err)
	streams := res.Data.(logqlmodel.Streams)
	var out []string
	for _, s := range streams {
		for _, e := range s.Entries {
			out = append(out, e.Line)
		}
	}
	sort.Strings(out)
	return out
}

// seedStreamRequest writes one line for stream {app="rnN"} at
// t0 + N minutes + 30 seconds and adds a delete request for that stream with
// StartTime t0 + N minutes and EndTime t0 + (N+1) minutes. The line is inside
// the request's range.
func seedStreamRequest(t *testing.T, conn driver.Conn, store *deletes.Store, tenant string, n int) {
	t.Helper()
	selector := fmt.Sprintf(`{app="rn%d"}`, n)
	w := &chstore.Writer{Conn: conn}
	rowTime := t0.Add(time.Duration(n) * time.Minute).Add(30 * time.Second)
	require.NoError(t, w.Write(context.Background(), tenant, []logproto.Stream{
		{Labels: selector, Entries: []logproto.Entry{{Timestamp: rowTime, Line: fmt.Sprintf("secret %d", n)}}},
	}))
	start := t0.Add(time.Duration(n) * time.Minute)
	end := t0.Add(time.Duration(n+1) * time.Minute)
	_, err := store.Add(context.Background(), tenant, selector,
		model.TimeFromUnixNano(start.UnixNano()), model.TimeFromUnixNano(end.UnixNano()))
	require.NoError(t, err)
}

func TestProcessor_MatchesQueryTimeFilter(t *testing.T) {
	p, store, conn, _ := newProcessor(t, "filter-and-delete", 0, time.Hour, t0, t0)

	w := &chstore.Writer{Conn: conn}
	base := t0
	// {app="a"}: keep, secret a, secret b, secret c(at end), secret d(just past end)
	aEntries := []logproto.Entry{
		{Timestamp: base, Line: "keep"},
		{Timestamp: base.Add(time.Millisecond), Line: "secret a"},
		{Timestamp: base.Add(2 * time.Millisecond), Line: "secret b"},
		{Timestamp: base.Add(3 * time.Millisecond), Line: "secret c"},
		{Timestamp: base.Add(3*time.Millisecond + time.Millisecond/2), Line: "secret d"},
	}
	// {app="b"}: other stream, must survive
	bEntries := []logproto.Entry{{Timestamp: base.Add(2 * time.Millisecond), Line: "secret x"}}
	require.NoError(t, w.Write(context.Background(), "t1", []logproto.Stream{
		{Labels: `{app="a"}`, Entries: aEntries},
		{Labels: `{app="b"}`, Entries: bEntries},
	}))

	// Delete request {app="a"} |~ "secret [a-c]" over [base, base+3ms].
	end := base.Add(3 * time.Millisecond)
	_, err := store.Add(context.Background(), "t1", `{app="a"} |~ "secret [a-c]"`,
		model.TimeFromUnixNano(base.UnixNano()), model.TimeFromUnixNano(end.UnixNano()))
	require.NoError(t, err)

	// The query-time view (what the API already hides) plus the untouched {app="b"} row.
	want := queryTimeLines(t, conn, store, `{app="a"}`, base, base.Add(time.Minute))
	want = append(want, "secret x")
	sort.Strings(want)

	require.NoError(t, p.ProcessDue(context.Background(), t0))

	// The surviving physical rows must equal the query-time view + secret x.
	got := lines(t, conn, "t1")
	sort.Strings(got)
	require.Equal(t, want, got, "physical deletion must match the query-time filter")

	// The request is now processed.
	reqs, err := store.Unprocessed(context.Background())
	require.NoError(t, err)
	require.Empty(t, reqs, "request should be marked processed")

	// A second ProcessDue is a no-op (rows unchanged).
	require.NoError(t, p.ProcessDue(context.Background(), t0))
	require.Equal(t, got, lines(t, conn, "t1"))
}

func TestProcessor_SelectorOnly(t *testing.T) {
	p, store, conn, _ := newProcessor(t, "filter-and-delete", 0, time.Hour, t0, t0)

	w := &chstore.Writer{Conn: conn}
	base := t0
	require.NoError(t, w.Write(context.Background(), "t1", []logproto.Stream{
		{Labels: `{app="a"}`, Entries: []logproto.Entry{{Timestamp: base, Line: "keep"}}},
		{Labels: `{app="b"}`, Entries: []logproto.Entry{{Timestamp: base, Line: "secret x"}, {Timestamp: base.Add(time.Second), Line: "secret y"}}},
	}))

	end := base.Add(time.Hour)
	_, err := store.Add(context.Background(), "t1", `{app="b"}`,
		model.TimeFromUnixNano(base.UnixNano()), model.TimeFromUnixNano(end.UnixNano()))
	require.NoError(t, err)

	require.NoError(t, p.ProcessDue(context.Background(), t0))

	got := lines(t, conn, "t1")
	sort.Strings(got)
	// The bare selector {app="b"} deletes all its rows; only {app="a"}/keep remains.
	require.Equal(t, []string{"keep"}, got)
}

func TestProcessor_RespectsCancelPeriod(t *testing.T) {
	// CancelPeriod 1h; now = created + 59m -> nothing is due.
	p, store, conn, _ := newProcessor(t, "filter-and-delete", time.Hour, time.Hour, t0.Add(59*time.Minute), t0)

	w := &chstore.Writer{Conn: conn}
	base := t0
	require.NoError(t, w.Write(context.Background(), "t1", []logproto.Stream{
		{Labels: `{app="a"}`, Entries: []logproto.Entry{{Timestamp: base, Line: "secret x"}}},
	}))
	end := base.Add(time.Hour)
	_, err := store.Add(context.Background(), "t1", `{app="a"}`,
		model.TimeFromUnixNano(base.UnixNano()), model.TimeFromUnixNano(end.UnixNano()))
	require.NoError(t, err)

	require.NoError(t, p.ProcessDue(context.Background(), t0.Add(59*time.Minute)))

	// The row is still there and the request is still unprocessed.
	got := lines(t, conn, "t1")
	require.Equal(t, []string{"secret x"}, got, "nothing deleted before the cancel period")
	reqs, err := store.Unprocessed(context.Background())
	require.NoError(t, err)
	require.Len(t, reqs, 1, "request still pending")
}

func TestProcessor_FaultIsolation(t *testing.T) {
	// Two due requests: req1's scan hits a transient failure, req2 must still
	// be processed in the same pass (per-request fault isolation), and req1 is
	// retried to completion on the next pass.
	conn, db := chtest.New(t)
	p, store, _ := buildProcessor(conn, db, "filter-and-delete", 0, time.Hour, t0, t0)

	w := &chstore.Writer{Conn: conn}
	base := t0
	require.NoError(t, w.Write(context.Background(), "t1", []logproto.Stream{
		{Labels: `{app="a"}`, Entries: []logproto.Entry{
			{Timestamp: base, Line: "keep a"},
			{Timestamp: base.Add(time.Millisecond), Line: "secret a"},
		}},
		{Labels: `{app="b"}`, Entries: []logproto.Entry{{Timestamp: base, Line: "secret b"}}},
	}))
	end := base.Add(time.Hour)
	_, err := store.Add(context.Background(), "t1", `{app="a"}`,
		model.TimeFromUnixNano(base.UnixNano()), model.TimeFromUnixNano(end.UnixNano()))
	require.NoError(t, err)
	_, err = store.Add(context.Background(), "t1", `{app="b"}`,
		model.TimeFromUnixNano(base.UnixNano()), model.TimeFromUnixNano(end.UnixNano()))
	require.NoError(t, err)

	// First pass with a conn that fails once: whichever request hits the
	// failure is skipped, the other must still be processed in the same pass.
	bad := &failConn{Conn: conn}
	p.Conn = bad
	err = p.ProcessDue(context.Background(), t0)
	require.Error(t, err, "the failed request must surface an error")
	remaining := lines(t, conn, "t1")
	_, aStill := contains(remaining, "secret a")
	_, bStill := contains(remaining, "secret b")
	require.NotEqual(t, aStill, bStill, "exactly one of the two requests was processed")
	reqs, err := store.Unprocessed(context.Background())
	require.NoError(t, err)
	require.Len(t, reqs, 1, "only the failed request is still pending")

	// Second pass (good conn): the remaining request completes.
	p.Conn = conn
	require.NoError(t, p.ProcessDue(context.Background(), t0))
	reqs, err = store.Unprocessed(context.Background())
	require.NoError(t, err)
	require.Empty(t, reqs, "the failed request was retried and marked processed")
}

func TestProcessor_RunQuietOnShutdown(t *testing.T) {
	p, _, _, _ := newProcessor(t, "filter-and-delete", time.Hour, time.Hour, time.Now(), time.Now())
	var buf bytes.Buffer
	p.Logger = log.NewLogfmtLogger(&buf)
	ctx, cancel := context.WithCancel(context.Background())
	cancel() // shutdown already requested: ProcessDue fails with context.Canceled
	p.Run(ctx)
	require.Empty(t, buf.String())
}

func TestProcessor_ParserStageScans(t *testing.T) {
	// {app="a"} | logfmt | level="debug" must take the scan path (not DeleteRange).
	p, store, conn, _ := newProcessor(t, "filter-and-delete", 0, time.Hour, t0, t0)

	w := &chstore.Writer{Conn: conn}
	base := t0
	require.NoError(t, w.Write(context.Background(), "t1", []logproto.Stream{
		{Labels: `{app="a"}`, Entries: []logproto.Entry{
			{Timestamp: base, Line: `level=debug msg="go away"`},
			{Timestamp: base.Add(time.Millisecond), Line: `level=info msg="keep me"`},
		}},
	}))
	end := base.Add(time.Hour)
	_, err := store.Add(context.Background(), "t1", `{app="a"} | logfmt | level="debug"`,
		model.TimeFromUnixNano(base.UnixNano()), model.TimeFromUnixNano(end.UnixNano()))
	require.NoError(t, err)

	require.NoError(t, p.ProcessDue(context.Background(), t0))

	got := lines(t, conn, "t1")
	sort.Strings(got)
	require.Equal(t, []string{`level=info msg="keep me"`}, got, "only the debug line deleted")
}

// storedRows counts a tenant's rows including those only masked by a
// lightweight DELETE (apply_deleted_mask=0 shows them).
func storedRows(t *testing.T, conn driver.Conn, tenant string) uint64 {
	t.Helper()
	var n uint64
	require.NoError(t, conn.QueryRow(context.Background(),
		"SELECT count() FROM logs WHERE tenant = ? SETTINGS apply_deleted_mask = 0", tenant).Scan(&n))
	return n
}

func seedSecret(t *testing.T, conn driver.Conn, store *deletes.Store) {
	t.Helper()
	w := &chstore.Writer{Conn: conn}
	require.NoError(t, w.Write(context.Background(), "t1", []logproto.Stream{
		{Labels: `{app="a"}`, Entries: []logproto.Entry{{Timestamp: t0, Line: "keep"}}},
		{Labels: `{app="b"}`, Entries: []logproto.Entry{{Timestamp: t0, Line: "secret x"}, {Timestamp: t0.Add(time.Second), Line: "secret y"}}},
	}))
	_, err := store.Add(context.Background(), "t1", `{app="b"}`,
		model.TimeFromUnixNano(t0.UnixNano()), model.TimeFromUnixNano(t0.Add(time.Hour).UnixNano()))
	require.NoError(t, err)
}

func TestProcessor_PhysicallyRemovesRows(t *testing.T) {
	p, store, conn, _ := newProcessor(t, "filter-and-delete", 0, time.Hour, t0, t0)
	seedSecret(t, conn, store)
	require.NoError(t, p.ProcessDue(context.Background(), t0))
	require.Equal(t, []string{"keep"}, lines(t, conn, "t1"))
	require.Equal(t, uint64(1), storedRows(t, conn, "t1"), "masked rows must be gone from disk")
}

// assertSecretKept checks that a seeded delete request removed nothing: all
// rows are on disk and the request is still pending (received), so the
// query-time filter keeps hiding the matching lines.
func assertSecretKept(t *testing.T, conn driver.Conn, store *deletes.Store) {
	t.Helper()
	got := lines(t, conn, "t1")
	sort.Strings(got)
	require.Equal(t, []string{"keep", "secret x", "secret y"}, got)
	require.Equal(t, uint64(3), storedRows(t, conn, "t1"), "no row may leave the disk")
	reqs, err := store.Unprocessed(context.Background())
	require.NoError(t, err)
	require.Len(t, reqs, 1, "the request stays pending")
	require.Equal(t, deletionproto.StatusReceived, reqs[0].Status)
}

func TestProcessor_FilterOnlyKeepsRows(t *testing.T) {
	p, store, conn, _ := newProcessor(t, "filter-only", 0, time.Hour, t0, t0)
	seedSecret(t, conn, store)
	require.NoError(t, p.ProcessDue(context.Background(), t0))
	assertSecretKept(t, conn, store)
}

func TestProcessor_DisabledOrInvalidModeKeepsRows(t *testing.T) {
	for _, mode := range []string{"disabled", "bogus"} {
		t.Run(mode, func(t *testing.T) {
			p, store, conn, _ := newProcessor(t, mode, 0, time.Hour, t0, t0)
			seedSecret(t, conn, store)
			err := p.ProcessDue(context.Background(), t0)
			if mode == "disabled" {
				require.NoError(t, err, "a disabled tenant is not an error")
			}
			assertSecretKept(t, conn, store)
		})
	}
}

// maskFailConn fails the first APPLY DELETED MASK, to check the next pass retries it.
type maskFailConn struct {
	driver.Conn
	failed bool
}

func (f *maskFailConn) Exec(ctx context.Context, q string, args ...any) error {
	if !f.failed && strings.Contains(q, "APPLY DELETED MASK") {
		f.failed = true
		return context.DeadlineExceeded
	}
	return f.Conn.Exec(ctx, q, args...)
}

func TestProcessor_RetriesDeletedMask(t *testing.T) {
	conn, db := chtest.New(t)
	fc := &maskFailConn{Conn: conn}
	p, store, _ := buildProcessor(fc, db, "filter-and-delete", 0, time.Hour, t0, t0)
	seedSecret(t, conn, store)

	require.Error(t, p.ProcessDue(context.Background(), t0))
	require.Equal(t, []string{"keep"}, lines(t, conn, "t1"), "rows are deleted even when the mask step fails")
	require.Equal(t, uint64(3), storedRows(t, conn, "t1"))

	require.NoError(t, p.ProcessDue(context.Background(), t0), "no request is due, the mask is retried")
	require.Equal(t, uint64(1), storedRows(t, conn, "t1"))
}

func TestProcessor_BatchSize(t *testing.T) {
	p, store, conn, _ := newProcessor(t, "filter-and-delete", 0, time.Hour, t0, t0)
	p.BatchSize = 2
	// Add the five requests in reverse StartTime order; the processor must sort
	// them by StartTime and apply the earliest first.
	for _, n := range []int{4, 3, 2, 1, 0} {
		seedStreamRequest(t, conn, store, "t1", n)
	}

	// Pass 1 applies the two earliest StartTimes (rn0, rn1).
	require.NoError(t, p.ProcessDue(context.Background(), t0))
	require.Equal(t, []string{"secret 2", "secret 3", "secret 4"}, lines(t, conn, "t1"))

	// Pass 2 applies the next two (rn2, rn3).
	require.NoError(t, p.ProcessDue(context.Background(), t0))
	require.Equal(t, []string{"secret 4"}, lines(t, conn, "t1"))

	// Pass 3 applies the last one (rn4).
	require.NoError(t, p.ProcessDue(context.Background(), t0))
	require.Empty(t, lines(t, conn, "t1"))

	reqs, err := store.Unprocessed(context.Background())
	require.NoError(t, err)
	require.Empty(t, reqs, "every request is processed")
}

func TestProcessor_BatchSizeIgnoresSkipped(t *testing.T) {
	p, store, conn, _ := newProcessor(t, "filter-and-delete", 0, time.Hour, t0, t0)
	// t2 is filter-only: its requests are skipped and must not count against the
	// batch. t1 is filter-and-delete.
	p.Limits = modeLimits{"t1": "filter-and-delete", "t2": "filter-only"}
	p.BatchSize = 1
	// The three filter-only requests carry the earliest StartTimes.
	for _, n := range []int{0, 1, 2} {
		seedStreamRequest(t, conn, store, "t2", n)
	}
	// The filter-and-delete request carries a later StartTime.
	seedStreamRequest(t, conn, store, "t1", 3)

	require.NoError(t, p.ProcessDue(context.Background(), t0))

	// The filter-and-delete request is applied in one pass even though three
	// earlier-StartTime requests were skipped.
	require.Empty(t, lines(t, conn, "t1"))
	// The filter-only requests were not applied; their lines remain.
	require.Equal(t, []string{"secret 0", "secret 1", "secret 2"}, lines(t, conn, "t2"))
	reqs, err := store.Unprocessed(context.Background())
	require.NoError(t, err)
	require.Len(t, reqs, 3, "the three filter-only requests stay pending")
}

func TestProcessor_BatchSizeLogsTruncation(t *testing.T) {
	p, store, conn, _ := newProcessor(t, "filter-and-delete", 0, time.Hour, t0, t0)
	p.BatchSize = 2
	var buf bytes.Buffer
	p.Logger = log.NewLogfmtLogger(&buf)
	for _, n := range []int{4, 3, 2, 1, 0} {
		seedStreamRequest(t, conn, store, "t1", n)
	}

	require.NoError(t, p.ProcessDue(context.Background(), t0))
	require.Contains(t, buf.String(), "Processing 2 of 5 delete requests. More requests will be processed in subsequent compactions")
}

func TestProcessor_BatchSizeCountsFailedRequest(t *testing.T) {
	conn, db := chtest.New(t)
	p, store, _ := buildProcessor(conn, db, "filter-and-delete", 0, time.Hour, t0, t0)
	p.BatchSize = 1
	for _, n := range []int{0, 1} {
		seedStreamRequest(t, conn, store, "t1", n)
	}

	// The first request (earliest StartTime) hits a transient failure. It still
	// uses the one slot, so the second request waits for the next pass.
	p.Conn = &failConn{Conn: conn}
	require.Error(t, p.ProcessDue(context.Background(), t0))
	require.Equal(t, []string{"secret 0", "secret 1"}, lines(t, conn, "t1"), "no request was applied")
	reqs, err := store.Unprocessed(context.Background())
	require.NoError(t, err)
	require.Len(t, reqs, 2)

	// The next pass retries the failed request; the second still waits.
	p.Conn = conn
	require.NoError(t, p.ProcessDue(context.Background(), t0))
	require.Equal(t, []string{"secret 1"}, lines(t, conn, "t1"))
}

func TestProcessor_BatchSizeIgnoresRequestsInCancelPeriod(t *testing.T) {
	conn, db := chtest.New(t)
	p, store, _ := buildProcessor(conn, db, "filter-and-delete", time.Hour, time.Hour, t0, t0)
	p.BatchSize = 1
	// Two young requests (created 10 minutes ago, still inside the 1 hour cancel
	// period) carry the earliest StartTimes. One old request carries the latest.
	store.Now = func() time.Time { return t0.Add(-10 * time.Minute) }
	for _, n := range []int{0, 1} {
		seedStreamRequest(t, conn, store, "t1", n)
	}
	store.Now = func() time.Time { return t0.Add(-2 * time.Hour) }
	seedStreamRequest(t, conn, store, "t1", 2)

	require.NoError(t, p.ProcessDue(context.Background(), t0))

	// The old request is applied although two earlier requests are not due.
	require.Equal(t, []string{"secret 0", "secret 1"}, lines(t, conn, "t1"))
	reqs, err := store.Unprocessed(context.Background())
	require.NoError(t, err)
	require.Len(t, reqs, 2, "the requests inside the cancel period stay pending")
}
