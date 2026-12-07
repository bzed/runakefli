package querylimits

import (
	"context"
	"errors"
	"time"

	"github.com/grafana/dskit/tenant"
	"github.com/prometheus/common/model"

	"github.com/grafana/loki/v3/pkg/iter"
	"github.com/grafana/loki/v3/pkg/logproto"
	"github.com/grafana/loki/v3/pkg/logql"
	querier_limits "github.com/grafana/loki/v3/pkg/querier/limits"
)

// Store is what the querier reads from; *chstore.Querier satisfies it.
type Store interface {
	// logql.Querier is Loki's SelectLogs and SelectSamples.
	logql.Querier
	// Label answers Loki's /loki/api/v1/label and /loki/api/v1/label/{name}/values.
	Label(ctx context.Context, req *logproto.LabelRequest) (*logproto.LabelResponse, error)
	// Series answers Loki's /loki/api/v1/series.
	Series(ctx context.Context, req *logproto.SeriesRequest) (*logproto.SeriesResponse, error)
	// IndexStats answers Loki's /loki/api/v1/index/stats.
	IndexStats(ctx context.Context, req *logproto.IndexStatsRequest) (*logproto.IndexStatsResponse, error)
	// Volume answers Loki's /loki/api/v1/index/volume.
	Volume(ctx context.Context, req *logproto.VolumeRequest) (*logproto.VolumeResponse, error)
	// DetectedLabels answers Loki's /loki/api/v1/detected_labels.
	DetectedLabels(ctx context.Context, req *logproto.DetectedLabelsRequest) (*logproto.DetectedLabelsResponse, error)
}

// Querier applies Loki's querier-layer admission to the store it wraps, so it
// takes the place of the store querier wherever the engine, the metadata
// endpoints, the patterns querier or the multi-tenant querier read it.
//
// It never writes into the request it was given: the clamped range goes into a
// copy, so a per-tenant clamp cannot leak into another tenant's sub-query.
type Querier struct {
	// Next is the store this querier reads.
	Next Store
	// Limits holds the per-tenant limits of the tenant in the context.
	Limits Limits
}

var _ Store = (*Querier)(nil)

// SelectLogs admits the query and reads the clamped range from Next. Loki's
// engine already applies query_timeout to a query, so this adds no deadline.
//
// Copied from grafana/loki@acaa752c17c1560eead5a33d04d63ed877d4a6de
// pkg/querier/querier.go (SingleTenantQuerier.SelectLogs, SelectSamples, Label,
// Series, IndexStats, Volume, DetectedLabels); modifications: it delegates to
// Next instead of splitting the query between ingesters and the store, it
// omits the ValidateAggregatedMetricQuery check, and it clamps a copy of the
// request instead of the request it was given.
func (q *Querier) SelectLogs(ctx context.Context, params logql.SelectLogParams) (iter.EntryIterator, error) {
	start, end, err := q.admit(ctx, params)
	if err != nil {
		return nil, err
	}
	return q.Next.SelectLogs(ctx, params.WithTimeRange(start, end))
}

// SelectSamples admits the query and reads the clamped range from Next. Loki's
// engine already applies query_timeout to a query, so this adds no deadline.
func (q *Querier) SelectSamples(ctx context.Context, params logql.SelectSampleParams) (iter.SampleIterator, error) {
	start, end, err := q.admit(ctx, params)
	if err != nil {
		return nil, err
	}
	return q.Next.SelectSamples(ctx, params.WithTimeRange(start, end))
}

// Label validates the range of a label query, then reads it from Next under the
// tenant's query_timeout.
func (q *Querier) Label(ctx context.Context, req *logproto.LabelRequest) (*logproto.LabelResponse, error) {
	userID, err := tenant.TenantID(ctx)
	if err != nil {
		return nil, err
	}
	start, end, err := querier_limits.ValidateQueryTimeRangeLimits(ctx, userID, q.Limits, *req.Start, *req.End)
	if err != nil {
		return nil, err
	}
	clamped := *req
	clamped.Start, clamped.End = &start, &end

	ctx, cancel := context.WithDeadline(ctx, time.Now().Add(q.Limits.QueryTimeout(ctx, userID)))
	defer cancel()
	return q.Next.Label(ctx, &clamped)
}

// Series validates the range of a series query, then reads it from Next under
// the tenant's query_timeout.
func (q *Querier) Series(ctx context.Context, req *logproto.SeriesRequest) (*logproto.SeriesResponse, error) {
	userID, err := tenant.TenantID(ctx)
	if err != nil {
		return nil, err
	}
	start, end, err := querier_limits.ValidateQueryTimeRangeLimits(ctx, userID, q.Limits, req.Start, req.End)
	if err != nil {
		return nil, err
	}
	clamped := *req
	clamped.Start, clamped.End = start, end

	ctx, cancel := context.WithDeadlineCause(ctx, time.Now().Add(q.Limits.QueryTimeout(ctx, userID)), errors.New("query timeout reached"))
	defer cancel()
	return q.Next.Series(ctx, &clamped)
}

// IndexStats validates the range of an index stats query, then reads it from
// Next under the tenant's query_timeout.
func (q *Querier) IndexStats(ctx context.Context, req *logproto.IndexStatsRequest) (*logproto.IndexStatsResponse, error) {
	userID, err := tenant.TenantID(ctx)
	if err != nil {
		return nil, err
	}
	start, end, err := querier_limits.ValidateQueryTimeRangeLimits(ctx, userID, q.Limits, req.From.Time(), req.Through.Time())
	if err != nil {
		return nil, err
	}
	clamped := *req
	clamped.From = model.TimeFromUnixNano(start.UnixNano())
	clamped.Through = model.TimeFromUnixNano(end.UnixNano())

	ctx, cancel := context.WithDeadline(ctx, time.Now().Add(q.Limits.QueryTimeout(ctx, userID)))
	defer cancel()
	return q.Next.IndexStats(ctx, &clamped)
}

// Volume reads from Next under the tenant's query_timeout. Loki applies no
// range limit here, so the request goes on as it came.
func (q *Querier) Volume(ctx context.Context, req *logproto.VolumeRequest) (*logproto.VolumeResponse, error) {
	userID, err := tenant.TenantID(ctx)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithDeadline(ctx, time.Now().Add(q.Limits.QueryTimeout(ctx, userID)))
	defer cancel()
	return q.Next.Volume(ctx, req)
}

// DetectedLabels validates the range of a detected labels query, then reads it
// from Next under the tenant's query_timeout.
func (q *Querier) DetectedLabels(ctx context.Context, req *logproto.DetectedLabelsRequest) (*logproto.DetectedLabelsResponse, error) {
	userID, err := tenant.TenantID(ctx)
	if err != nil {
		return nil, err
	}
	start, end, err := querier_limits.ValidateQueryTimeRangeLimits(ctx, userID, q.Limits, req.Start, req.End)
	if err != nil {
		return nil, err
	}
	clamped := *req
	clamped.Start, clamped.End = start, end

	ctx, cancel := context.WithDeadline(ctx, time.Now().Add(q.Limits.QueryTimeout(ctx, userID)))
	defer cancel()
	return q.Next.DetectedLabels(ctx, &clamped)
}

// admit runs Loki's matcher cap and lookback clamp over the selector of p.
// Loki's ValidateQueryRequest takes the same logql.QueryParams.
func (q *Querier) admit(ctx context.Context, p logql.QueryParams) (time.Time, time.Time, error) {
	sel, err := p.LogSelector()
	if err != nil {
		return time.Time{}, time.Time{}, err
	}
	return Admit(ctx, q.Limits, sel, p.GetStart(), p.GetEnd())
}
