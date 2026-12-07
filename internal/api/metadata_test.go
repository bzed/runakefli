package api_test

import (
	"net/http"
	"net/url"
	"strconv"
	"testing"
	"time"

	"github.com/grafana/loki/v3/pkg/validation"
	"github.com/stretchr/testify/require"
)

func TestAPI_SeriesAndLabelValues(t *testing.T) {
	srv := newServer(t, true)
	now := time.Now()
	pushOne(t, srv.URL, "t1", now)
	q := url.Values{"start": {strconv.FormatInt(now.Add(-time.Hour).UnixNano(), 10)}, "end": {strconv.FormatInt(now.Add(time.Minute).UnixNano(), 10)}}

	code, body := do(t, http.MethodGet, srv.URL+"/loki/api/v1/label/env/values?"+q.Encode(), "t1", "")
	require.Equal(t, http.StatusOK, code, body)
	require.JSONEq(t, `{"status":"success","data":["dev"]}`, body)

	q.Set("match[]", `{app="a"}`)
	code, body = do(t, http.MethodGet, srv.URL+"/loki/api/v1/series?"+q.Encode(), "t1", "")
	require.Equal(t, http.StatusOK, code, body)
	// The response may include discovered fields like service_name
	require.Contains(t, body, `"app":"a"`)
	require.Contains(t, body, `"env":"dev"`)
}

func TestAPI_InstantQuery(t *testing.T) {
	srv := newServer(t, true)
	now := time.Now()
	pushOne(t, srv.URL, "t1", now)
	q := url.Values{"query": {`count_over_time({app="a"}[5m])`}, "time": {strconv.FormatInt(now.Add(time.Second).UnixNano(), 10)}}
	code, body := do(t, http.MethodGet, srv.URL+"/loki/api/v1/query?"+q.Encode(), "t1", "")
	require.Equal(t, http.StatusOK, code, body)
	require.Contains(t, body, `"resultType":"vector"`)

	q.Set("query", `{app="a"}`) // a log query is not a valid instant query (Loki)
	code, _ = do(t, http.MethodGet, srv.URL+"/loki/api/v1/query?"+q.Encode(), "t1", "")
	require.Equal(t, http.StatusBadRequest, code)

	code, _ = do(t, http.MethodGet, srv.URL+"/loki/api/v1/query?query=%7B", "t1", "")
	require.Equal(t, http.StatusBadRequest, code)
}

func TestAPI_BuildInfo(t *testing.T) {
	srv := newServer(t, false)
	code, body := do(t, http.MethodGet, srv.URL+"/loki/api/v1/status/buildinfo", "", "")
	require.Equal(t, http.StatusOK, code)
	require.Contains(t, body, `"goVersion"`)
}

func TestAPI_LabelValuesByNameAndBadQueries(t *testing.T) {
	srv := newServer(t, true)
	now := time.Now()
	pushOne(t, srv.URL, "t1", now)
	q := url.Values{"start": {strconv.FormatInt(now.Add(-time.Hour).UnixNano(), 10)}, "end": {strconv.FormatInt(now.Add(time.Minute).UnixNano(), 10)}}

	// /label/{name}/values sets req.Name via the path value.
	code, body := do(t, http.MethodGet, srv.URL+"/loki/api/v1/label/env/values?"+q.Encode(), "t1", "")
	require.Equal(t, http.StatusOK, code, body)
	require.JSONEq(t, `{"status":"success","data":["dev"]}`, body)

	// A malformed series query is a 400, not a panic.
	badMatch := url.Values{"match": {"{bad"}}
	code, _ = do(t, http.MethodGet, srv.URL+"/loki/api/v1/series?"+q.Encode()+"&"+badMatch.Encode(), "t1", "")
	require.Equal(t, http.StatusBadRequest, code)
}

// TestAPI_MetadataRejectsOverLongRange checks that the metadata endpoints and
// patterns run through the querier layer's time-range limits: a range longer
// than max_query_length (Loki's default 721h) is rejected with 400 and Loki's
// message. index/volume keeps Loki's behaviour of no range check there: the
// same range answers 200.
func TestAPI_MetadataRejectsOverLongRange(t *testing.T) {
	srv := newServer(t, true)
	now := time.Now()
	start := strconv.FormatInt(now.Add(-800*time.Hour).UnixNano(), 10)
	end := strconv.FormatInt(now.UnixNano(), 10)
	for _, tc := range []struct {
		path string
		v    url.Values
	}{
		{"/loki/api/v1/labels", url.Values{"start": {start}, "end": {end}}},
		{"/loki/api/v1/label/app/values", url.Values{"start": {start}, "end": {end}}},
		{"/loki/api/v1/series", url.Values{"match": {`{app="a"}`}, "start": {start}, "end": {end}}},
		{"/loki/api/v1/index/stats", url.Values{"query": {`{app="a"}`}, "start": {start}, "end": {end}}},
		{"/loki/api/v1/detected_labels", url.Values{"query": {`{app="a"}`}, "start": {start}, "end": {end}}},
		{"/loki/api/v1/patterns", url.Values{"query": {`{app="a"}`}, "start": {start}, "end": {end}}},
	} {
		t.Run(tc.path, func(t *testing.T) {
			code, body := do(t, http.MethodGet, srv.URL+tc.path+"?"+tc.v.Encode(), "t1", "")
			require.Equal(t, http.StatusBadRequest, code, body)
			require.Contains(t, body, "the query time range exceeds the limit")
		})
	}
	// Loki applies no range check to index/volume: the same range answers 200.
	code, body := do(t, http.MethodGet, srv.URL+"/loki/api/v1/index/volume?"+url.Values{
		"query": {`{app="a"}`}, "start": {start}, "end": {end},
	}.Encode(), "t1", "")
	require.Equal(t, http.StatusOK, code, body)
}

// TestAPI_PatternsMatcherCap checks that patterns run through the querier
// layer's matcher cap: a selector with more matchers than
// max_streams_matchers_per_query is rejected with Loki's message.
func TestAPI_PatternsMatcherCap(t *testing.T) {
	srv, _ := newServerConnWithLimits(t, true, func(l *validation.Limits) {
		l.MaxStreamsMatchersPerQuery = 1
	})
	now := time.Now()
	code, body := do(t, http.MethodGet, srv.URL+"/loki/api/v1/patterns?"+url.Values{
		"query": {`{app="a",env="b"}`},
		"start": {strconv.FormatInt(now.Add(-time.Hour).UnixNano(), 10)},
		"end":   {strconv.FormatInt(now.UnixNano(), 10)},
	}.Encode(), "t1", "")
	require.Equal(t, http.StatusBadRequest, code, body)
	require.Contains(t, body, "max streams matchers per query exceeded")
}
