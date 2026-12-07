// Package querylimits gives every store read the admission Loki's
// SingleTenantQuerier applies before it reads: the per-tenant matcher cap and
// the max_query_lookback clamp for log and sample queries, and the query
// time-range limits with a query_timeout deadline for the metadata endpoints.
package querylimits

import (
	"context"
	"net/http"
	"time"

	"github.com/go-kit/log/level"
	"github.com/grafana/dskit/httpgrpc"
	"github.com/grafana/dskit/tenant"
	"github.com/prometheus/common/model"

	"github.com/grafana/loki/v3/pkg/logql/syntax"
	querier_limits "github.com/grafana/loki/v3/pkg/querier/limits"
	util_log "github.com/grafana/loki/v3/pkg/util/log"
	"github.com/grafana/loki/v3/pkg/util/spanlogger"
	util_validation "github.com/grafana/loki/v3/pkg/util/validation"
)

// Limits is the subset of Loki's querier limits this layer reads;
// *validation.Overrides satisfies it.
type Limits interface {
	// TimeRangeLimits is Loki's MaxQueryLookback and MaxQueryLength.
	querier_limits.TimeRangeLimits
	// MaxStreamsMatchersPerQuery is Loki's querier.max-streams-matcher-per-query.
	MaxStreamsMatchersPerQuery(ctx context.Context, userID string) int
	// QueryTimeout is Loki's querier.query-timeout.
	QueryTimeout(ctx context.Context, userID string) time.Duration
}

// Admit applies the matcher cap and the max_query_lookback clamp of Loki's
// ValidateQueryRequest to the selector and returns the clamped [start, end].
//
// It leaves out the max_query_length check of ValidateQueryRequest: the query
// frontend applies that check to the request range, and this layer sees the
// range plus the [range] window of a metric query, so checking it here would
// reject queries that are within the limit. The metadata methods keep Loki's
// full ValidateQueryTimeRangeLimits.
//
// Copied from grafana/loki@acaa752c17c1560eead5a33d04d63ed877d4a6de
// pkg/querier/limits/validation.go (ValidateQueryRequest and the lookback and
// too-old parts of ValidateQueryTimeRangeLimits); modifications: it takes the
// selector and the range directly instead of a logql.QueryParams, and it skips
// the max_query_length check.
func Admit(ctx context.Context, limits Limits, sel syntax.LogSelectorExpr, start, end time.Time) (time.Time, time.Time, error) {
	userID, err := tenant.TenantID(ctx)
	if err != nil {
		return time.Time{}, time.Time{}, err
	}

	matchers := sel.Matchers()
	maxStreamMatchersPerQuery := limits.MaxStreamsMatchersPerQuery(ctx, userID)
	if len(matchers) > maxStreamMatchersPerQuery {
		return time.Time{}, time.Time{}, httpgrpc.Errorf(http.StatusBadRequest,
			"max streams matchers per query exceeded, matchers-count > limit (%d > %d)", len(matchers), maxStreamMatchersPerQuery)
	}

	// Clamp the time range based on the max query lookback. Loki reads its
	// "now" through a package variable; this package uses time.Now and has no
	// test that needs to pin it.
	now := time.Now()
	maxQueryLookback := limits.MaxQueryLookback(ctx, userID)
	if maxQueryLookback > 0 && start.Before(now.Add(-maxQueryLookback)) {
		origStartTime := start
		start = now.Add(-maxQueryLookback)

		// Loki's global logger, as spanlogger.FromContext requires a fallback.
		level.Debug(spanlogger.FromContext(ctx, util_log.Logger)).Log( //nolint:gosec // G104: go-kit logger errors are not actionable
			"msg", "the start time of the query has been manipulated because of the 'max query lookback' setting",
			"original", origStartTime,
			"updated", start)
	}
	if end.Before(start) {
		return time.Time{}, time.Time{}, httpgrpc.Errorf(http.StatusBadRequest, util_validation.ErrQueryTooOld, model.Duration(maxQueryLookback))
	}
	return start, end, nil
}
