package api

import (
	"context"
	"net/http"

	"github.com/grafana/dskit/httpgrpc"
	"github.com/grafana/dskit/tenant"
	"github.com/grafana/loki/v3/pkg/logproto"

	"github.com/bzed/runakefli/internal/multitenant"
)

// tenantIndex answers the index and drilldown endpoints for the single tenant
// in the context. The querier behind the endpoints applies Loki's query
// time-range limits and query_timeout, so this layer only checks the tenant
// and volume_enabled. Under multitenant.Index the checks run once per tenant,
// so one tenant with volume disabled fails the whole request, as in Loki.
type tenantIndex struct{ a *API }

func (t tenantIndex) IndexStats(ctx context.Context, r *logproto.IndexStatsRequest) (*logproto.IndexStatsResponse, error) {
	return t.a.Q.IndexStats(ctx, r)
}

func (t tenantIndex) Volume(ctx context.Context, r *logproto.VolumeRequest) (*logproto.VolumeResponse, error) {
	tenantID, err := tenant.TenantID(ctx)
	if err != nil {
		return nil, err
	}
	if !t.a.Limits.VolumeEnabled(tenantID) {
		return nil, httpgrpc.Errorf(http.StatusNotFound, "not found")
	}
	return t.a.Q.Volume(ctx, r)
}

func (t tenantIndex) DetectedLabels(ctx context.Context, r *logproto.DetectedLabelsRequest) (*logproto.DetectedLabelsResponse, error) {
	if _, err := tenant.TenantID(ctx); err != nil {
		return nil, err
	}
	return t.a.Q.DetectedLabels(ctx, r)
}

func (t tenantIndex) Patterns(ctx context.Context, r *logproto.QueryPatternsRequest) (*logproto.QueryPatternsResponse, error) {
	return t.a.Patterns.Query(ctx, r)
}

// index returns what the codec handler calls for the index and drilldown
// endpoints: the per-tenant adapter, fanned out when multi-tenant queries are on.
func (a *API) index() multitenant.IndexStore {
	var idx multitenant.IndexStore = tenantIndex{a: a}
	if a.MultiTenant {
		idx = &multitenant.Index{Next: idx}
	}
	return idx
}
