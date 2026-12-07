package querylimits_test

import (
	"context"
	"flag"
	"net/http"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/grafana/dskit/httpgrpc"
	"github.com/grafana/dskit/user"
	"github.com/grafana/loki/v3/pkg/iter"
	"github.com/grafana/loki/v3/pkg/logproto"
	"github.com/grafana/loki/v3/pkg/logql"
	"github.com/grafana/loki/v3/pkg/logql/syntax"
	"github.com/grafana/loki/v3/pkg/querier/plan"
	"github.com/grafana/loki/v3/pkg/validation"
	"github.com/prometheus/common/model"
	"github.com/stretchr/testify/require"

	"github.com/bzed/runakefli/internal/querylimits"
)

// store is the querier's downstream: it records the range and the deadline of
// every call it gets and returns an empty result.
type store struct {
	mu    sync.Mutex
	calls []call
}

// call is one request the querier passed to the store.
type call struct {
	method      string
	start, end  time.Time
	deadline    time.Time
	hasDeadline bool
}

var _ querylimits.Store = (*store)(nil)

func (s *store) record(ctx context.Context, method string, start, end time.Time) {
	d, ok := ctx.Deadline()
	if !ok {
		d = time.Time{}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.calls = append(s.calls, call{method: method, start: start, end: end, deadline: d, hasDeadline: ok})
}

// recorded returns the calls so far, oldest first.
func (s *store) recorded() []call {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.calls)
}

func (s *store) SelectLogs(ctx context.Context, p logql.SelectLogParams) (iter.EntryIterator, error) {
	s.record(ctx, "SelectLogs", p.Start, p.End)
	return iter.NoopEntryIterator, nil
}

func (s *store) SelectSamples(ctx context.Context, p logql.SelectSampleParams) (iter.SampleIterator, error) {
	s.record(ctx, "SelectSamples", p.Start, p.End)
	return iter.NoopSampleIterator, nil
}

func (s *store) Label(ctx context.Context, req *logproto.LabelRequest) (*logproto.LabelResponse, error) {
	s.record(ctx, "Label", *req.Start, *req.End)
	return &logproto.LabelResponse{}, nil
}

func (s *store) Series(ctx context.Context, req *logproto.SeriesRequest) (*logproto.SeriesResponse, error) {
	s.record(ctx, "Series", req.Start, req.End)
	return &logproto.SeriesResponse{}, nil
}

func (s *store) IndexStats(ctx context.Context, req *logproto.IndexStatsRequest) (*logproto.IndexStatsResponse, error) {
	s.record(ctx, "IndexStats", req.From.Time(), req.Through.Time())
	return &logproto.IndexStatsResponse{}, nil
}

func (s *store) Volume(ctx context.Context, req *logproto.VolumeRequest) (*logproto.VolumeResponse, error) {
	s.record(ctx, "Volume", req.From.Time(), req.Through.Time())
	return &logproto.VolumeResponse{}, nil
}

func (s *store) DetectedLabels(ctx context.Context, req *logproto.DetectedLabelsRequest) (*logproto.DetectedLabelsResponse, error) {
	s.record(ctx, "DetectedLabels", req.Start, req.End)
	return &logproto.DetectedLabelsResponse{}, nil
}

// limits returns Loki's per-tenant overrides with the test's changes applied
// on top of Loki's own defaults.
func limits(t *testing.T, mut func(*validation.Limits)) *validation.Overrides {
	t.Helper()
	var l validation.Limits
	l.RegisterFlags(flag.NewFlagSet("querylimits", flag.PanicOnError))
	if mut != nil {
		mut(&l)
	}
	o, err := validation.NewOverrides(l, nil)
	require.NoError(t, err)
	return o
}

func logParams(t *testing.T, selector string, start, end time.Time) logql.SelectLogParams {
	t.Helper()
	sel, err := syntax.ParseLogSelector(selector, true)
	require.NoError(t, err)
	return logql.SelectLogParams{QueryRequest: &logproto.QueryRequest{
		Selector: selector, Start: start, End: end, Direction: logproto.FORWARD,
		Plan: &plan.QueryPlan{AST: sel},
	}}
}

func sampleParams(t *testing.T, expr string, start, end time.Time) logql.SelectSampleParams {
	t.Helper()
	parsed, err := syntax.ParseSampleExpr(expr)
	require.NoError(t, err)
	return logql.SelectSampleParams{SampleQueryRequest: &logproto.SampleQueryRequest{
		Selector: expr, Start: start, End: end,
		Plan: &plan.QueryPlan{AST: parsed},
	}}
}

// metaCase is one method of the querier, called with a time range.
type metaCase struct {
	name string
	// rangeCheck marks the methods that apply Loki's full query time range
	// limits, max_query_length included.
	rangeCheck bool
	call       func(q *querylimits.Querier, ctx context.Context, start, end time.Time) error
}

// metaCases returns every method of the querier. None of them reads the store
// before the admission, so an error here means the admission rejected the
// request.
func metaCases(t *testing.T) []metaCase {
	t.Helper()
	return []metaCase{
		{"SelectLogs", false, func(q *querylimits.Querier, ctx context.Context, start, end time.Time) error {
			_, err := q.SelectLogs(ctx, logParams(t, `{app="a"}`, start, end))
			return err
		}},
		{"SelectSamples", false, func(q *querylimits.Querier, ctx context.Context, start, end time.Time) error {
			_, err := q.SelectSamples(ctx, sampleParams(t, `count_over_time({app="a"}[1m])`, start, end))
			return err
		}},
		{"Label", true, func(q *querylimits.Querier, ctx context.Context, start, end time.Time) error {
			_, err := q.Label(ctx, &logproto.LabelRequest{Start: &start, End: &end})
			return err
		}},
		{"Series", true, func(q *querylimits.Querier, ctx context.Context, start, end time.Time) error {
			_, err := q.Series(ctx, &logproto.SeriesRequest{Start: start, End: end})
			return err
		}},
		{"IndexStats", true, func(q *querylimits.Querier, ctx context.Context, start, end time.Time) error {
			_, err := q.IndexStats(ctx, &logproto.IndexStatsRequest{
				From:    model.TimeFromUnixNano(start.UnixNano()),
				Through: model.TimeFromUnixNano(end.UnixNano()),
			})
			return err
		}},
		{"Volume", false, func(q *querylimits.Querier, ctx context.Context, start, end time.Time) error {
			_, err := q.Volume(ctx, &logproto.VolumeRequest{
				From:     model.TimeFromUnixNano(start.UnixNano()),
				Through:  model.TimeFromUnixNano(end.UnixNano()),
				Matchers: `{app="a"}`,
			})
			return err
		}},
		{"DetectedLabels", true, func(q *querylimits.Querier, ctx context.Context, start, end time.Time) error {
			_, err := q.DetectedLabels(ctx, &logproto.DetectedLabelsRequest{Start: start, End: end})
			return err
		}},
	}
}

// tenant returns a context with the single tenant in it.
func tenant(orgID string) context.Context {
	return user.InjectOrgID(context.Background(), orgID)
}

func TestSelectLogs_MatcherCap(t *testing.T) {
	s := &store{}
	q := &querylimits.Querier{Next: s, Limits: limits(t, func(l *validation.Limits) {
		l.MaxStreamsMatchersPerQuery = 2
	})}
	now := time.Now()
	_, err := q.SelectLogs(tenant("t"), logParams(t, `{a="1",b="2",c="3"}`, now.Add(-time.Hour), now))
	require.Error(t, err)
	require.Contains(t, err.Error(), "max streams matchers per query exceeded, matchers-count > limit (3 > 2)")
	resp, ok := httpgrpc.HTTPResponseFromError(err)
	require.True(t, ok)
	require.Equal(t, int32(http.StatusBadRequest), resp.Code)
	require.Empty(t, s.recorded())
}

func TestSelectSamples_LookbackClamp(t *testing.T) {
	s := &store{}
	q := &querylimits.Querier{Next: s, Limits: limits(t, func(l *validation.Limits) {
		l.MaxQueryLookback = model.Duration(time.Hour)
	})}
	now := time.Now()
	params := sampleParams(t, `count_over_time({app="a"}[1m])`, now.Add(-3*time.Hour), now)
	_, err := q.SelectSamples(tenant("t"), params)
	require.NoError(t, err)
	got := s.recorded()
	require.Len(t, got, 1)
	require.WithinDuration(t, now.Add(-time.Hour), got[0].start, time.Second)
	require.True(t, got[0].end.Equal(now))
	// The caller's request keeps its own range.
	require.True(t, params.Start.Equal(now.Add(-3*time.Hour)))
}

func TestSelectSamples_NoLengthCheck(t *testing.T) {
	s := &store{}
	q := &querylimits.Querier{Next: s, Limits: limits(t, nil)}
	now := time.Now()
	// 744h is over the default max_query_length of 721h; the querier layer
	// leaves that check to the query frontend.
	_, err := q.SelectSamples(tenant("t"), sampleParams(t, `count_over_time({app="a"}[1m])`, now.Add(-744*time.Hour), now))
	require.NoError(t, err)
	got := s.recorded()
	require.Len(t, got, 1)
	require.True(t, got[0].start.Equal(now.Add(-744*time.Hour)))
	require.True(t, got[0].end.Equal(now))
}

func TestSelect_NoPlan(t *testing.T) {
	s := &store{}
	q := &querylimits.Querier{Next: s, Limits: limits(t, nil)}
	now := time.Now()
	// Without a query plan there is no selector, so there is nothing to admit.
	_, err := q.SelectLogs(tenant("t"), logql.SelectLogParams{QueryRequest: &logproto.QueryRequest{Start: now, End: now}})
	require.Error(t, err)
	require.Empty(t, s.recorded())
}

func TestSelect_RangeEntirelyBeforeLookback(t *testing.T) {
	s := &store{}
	q := &querylimits.Querier{Next: s, Limits: limits(t, func(l *validation.Limits) {
		l.MaxQueryLookback = model.Duration(time.Hour)
	})}
	now := time.Now()
	_, err := q.SelectSamples(tenant("t"), sampleParams(t, `count_over_time({app="a"}[1m])`, now.Add(-5*time.Hour), now.Add(-4*time.Hour)))
	require.Error(t, err)
	require.Contains(t, err.Error(), "this data is no longer available, it is past now - max_query_lookback")
	resp, ok := httpgrpc.HTTPResponseFromError(err)
	require.True(t, ok)
	require.Equal(t, int32(http.StatusBadRequest), resp.Code)
	require.Empty(t, s.recorded())
}

func TestSelect_NoDeadline(t *testing.T) {
	s := &store{}
	q := &querylimits.Querier{Next: s, Limits: limits(t, nil)}
	now := time.Now()
	_, err := q.SelectLogs(tenant("t"), logParams(t, `{app="a"}`, now.Add(-time.Hour), now))
	require.NoError(t, err)
	_, err = q.SelectSamples(tenant("t"), sampleParams(t, `count_over_time({app="a"}[1m])`, now.Add(-time.Hour), now))
	require.NoError(t, err)
	got := s.recorded()
	require.Len(t, got, 2)
	for _, c := range got {
		require.False(t, c.hasDeadline, "%s got a deadline", c.method)
	}
}

func TestMetadata_DeadlineAndLength(t *testing.T) {
	for _, tc := range metaCases(t) {
		if !tc.rangeCheck {
			continue
		}
		t.Run(tc.name, func(t *testing.T) {
			s := &store{}
			q := &querylimits.Querier{Next: s, Limits: limits(t, func(l *validation.Limits) {
				l.QueryTimeout = model.Duration(5 * time.Minute)
			})}
			ctx := tenant("t")
			before := time.Now()
			require.NoError(t, tc.call(q, ctx, before.Add(-time.Hour), before))
			got := s.recorded()
			require.Len(t, got, 1)
			require.True(t, got[0].hasDeadline)
			require.WithinDuration(t, before.Add(5*time.Minute), got[0].deadline, 5*time.Second)

			// 800h is over the default max_query_length of 721h.
			require.ErrorContains(t, tc.call(q, ctx, time.Now().Add(-800*time.Hour), time.Now()),
				"the query time range exceeds the limit")
			require.Len(t, s.recorded(), 1)
		})
	}
}

func TestVolume_DeadlineNoRangeCheck(t *testing.T) {
	s := &store{}
	q := &querylimits.Querier{Next: s, Limits: limits(t, func(l *validation.Limits) {
		l.QueryTimeout = model.Duration(5 * time.Minute)
	})}
	from, through := time.Now().Add(-800*time.Hour), time.Now()
	before := time.Now()
	_, err := q.Volume(tenant("t"), &logproto.VolumeRequest{
		From:     model.TimeFromUnixNano(from.UnixNano()),
		Through:  model.TimeFromUnixNano(through.UnixNano()),
		Matchers: `{app="a"}`,
	})
	require.NoError(t, err)
	got := s.recorded()
	require.Len(t, got, 1)
	// The request reached the store unchanged, and the store got the deadline.
	require.True(t, got[0].start.Equal(model.TimeFromUnixNano(from.UnixNano()).Time()))
	require.True(t, got[0].end.Equal(model.TimeFromUnixNano(through.UnixNano()).Time()))
	require.True(t, got[0].hasDeadline)
	require.WithinDuration(t, before.Add(5*time.Minute), got[0].deadline, 5*time.Second)
}

func TestMetadata_DoesNotMutateRequest(t *testing.T) {
	s := &store{}
	q := &querylimits.Querier{Next: s, Limits: limits(t, func(l *validation.Limits) {
		l.MaxQueryLookback = model.Duration(time.Hour)
	})}
	ctx := tenant("t")
	now := time.Now()
	start := now.Add(-3 * time.Hour)
	end := now

	// The caller's request keeps its own pointers and its own range; only the
	// copy the querier hands to the store is clamped.
	label := &logproto.LabelRequest{Start: &start, End: &end}
	_, err := q.Label(ctx, label)
	require.NoError(t, err)
	require.Same(t, &start, label.Start)
	require.WithinDuration(t, now.Add(-3*time.Hour), *label.Start, time.Second)

	detected := &logproto.DetectedLabelsRequest{Start: start, End: end}
	_, err = q.DetectedLabels(ctx, detected)
	require.NoError(t, err)
	require.WithinDuration(t, now.Add(-3*time.Hour), detected.Start, time.Second)

	for _, c := range s.recorded() {
		require.WithinDuration(t, now.Add(-time.Hour), c.start, time.Second)
	}
}

func TestQuerier_NoTenant(t *testing.T) {
	s := &store{}
	q := &querylimits.Querier{Next: s, Limits: limits(t, nil)}
	now := time.Now()
	for _, tc := range metaCases(t) {
		t.Run(tc.name, func(t *testing.T) {
			require.Error(t, tc.call(q, context.Background(), now.Add(-time.Hour), now))
		})
	}
	require.Empty(t, s.recorded())
}
