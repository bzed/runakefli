# Security audit run-2 fixes Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Give every store read Loki's querier-layer limits, bound delete processing per pass with Loki's `compactor.delete_batch_size`, and fix four small hardening items, on branch `fix/security-audit-run2`.

**Architecture:** A new `internal/querylimits` package holds a wrapper around `chstore.Querier` that does what Loki's `SingleTenantQuerier` does before reading: the matcher cap and the lookback clamp on `SelectLogs`/`SelectSamples`, and the range check and `query_timeout` deadline on the metadata methods. The engine, the multi-tenant querier, the index endpoints and patterns all read through it, and Tier A runs the same check itself. The ruler is covered through the engine.

**Tech Stack:** Go, Loki @ `acaa752c17c1560eead5a33d04d63ed877d4a6de` (do not bump), dskit, ClickHouse 26.9 for tests.

**Spec:** `docs/superpowers/specs/2026-12-07-security-audit-run2-design.md`. Read it before Task 1; it carries the reasons (especially why `SelectLogs`/`SelectSamples` skip `max_query_length`).

## Global Constraints

- Follow `AGENTS.md`: `make check` passes before every commit (gofmt/goimports, vet, golangci-lint, govulncheck, `-race` tests, coverage ≥ 85 %).
- ClickHouse for tests: `podman run -d -p 9000:9000 -e CLICKHOUSE_SKIP_USER_SETUP=1 docker.io/clickhouse/clickhouse-server:26.9`.
- Never bump `LOKI_COMMIT`. Code copied from Loki starts with `// Copied from grafana/loki@acaa752c17c1560eead5a33d04d63ed877d4a6de <path>; modifications: <list>`.
- Use Loki's exact config keys, defaults and messages; get them by calling Loki's functions or using its constants wherever possible.
- Every user-visible change adds a line to `CHANGELOG.md` under `## [Unreleased]` (`### Fixed` / `### Added`; create the heading if missing) in the same commit.
- Every observable difference from Loki goes into `docs/divergences.md` in the same commit. Divergence text and other `docs/` text follow ASD-STE100 to 80 % (see `AGENTS.md`).
- TDD: write the test, watch it fail, then implement. No sleeps in tests; use `require.Eventually`. Never `t.Parallel()` in ruler tests.
- Commit messages end with `Co-Authored-By: Claude Opus 5.5 <noreply@anthropic.com>`.
- Temporary files only under `/tmp` or `t.TempDir()`, never `$HOME`.

## Review Focus

1. **Multi-tenant requests (`a|b`) with different per-tenant lookbacks**: each tenant's sub-request is clamped with its own limit, and neither tenant's clamp leaks into the other's request. (Task 3 test.)
2. **An in-limit metric query over a long range** (720h of `rate({app="a"}[1d])` with the default 721h `max_query_length`) still answers 200 and still uses Tier A. (Task 1 and Task 2 tests.)
3. **A tail** keeps streaming beyond `query_timeout`: its live polls read the raw querier without a deadline. (Task 3 test.)
4. **`query_timeout` reached on a metadata endpoint**: the request fails with an error, and the handler does not hang or panic. (Task 1 test, deadline seen by `Next`.)
5. **A delete pass with more due requests than `delete_batch_size`, where filter-only tenants' requests come first**: skipped requests do not use the batch, so filter-and-delete requests still get processed. (Task 4 test.)

---

### Task 1: `internal/querylimits` — Loki's querier-layer admission

**Files:**
- Create: `internal/querylimits/admit.go` (the copied validation), `internal/querylimits/querier.go` (the wrapper), `internal/querylimits/querier_test.go`, `internal/querylimits/main_test.go` (`goleak.VerifyTestMain`, as other packages do)

**Interfaces:**
- Produces:
  ```go
  package querylimits

  // Limits is the subset of Loki's querier limits this layer reads;
  // *validation.Overrides satisfies it.
  type Limits interface {
      querier_limits.TimeRangeLimits // MaxQueryLookback, MaxQueryLength
      MaxStreamsMatchersPerQuery(ctx context.Context, userID string) int
      QueryTimeout(ctx context.Context, userID string) time.Duration
  }

  // Store is what the wrapper reads from; *chstore.Querier satisfies it.
  type Store interface {
      logql.Querier // SelectLogs, SelectSamples
      Label(ctx context.Context, req *logproto.LabelRequest) (*logproto.LabelResponse, error)
      Series(ctx context.Context, req *logproto.SeriesRequest) (*logproto.SeriesResponse, error)
      IndexStats(ctx context.Context, req *logproto.IndexStatsRequest) (*logproto.IndexStatsResponse, error)
      Volume(ctx context.Context, req *logproto.VolumeRequest) (*logproto.VolumeResponse, error)
      DetectedLabels(ctx context.Context, req *logproto.DetectedLabelsRequest) (*logproto.DetectedLabelsResponse, error)
  }

  type Querier struct {
      Next   Store
      Limits Limits
  }
  // Querier implements Store.

  // Admit applies the matcher cap and the max_query_lookback clamp of Loki's
  // ValidateQueryRequest (no max_query_length check) for the single tenant in
  // ctx and returns the clamped [start, end].
  func Admit(ctx context.Context, limits Limits, sel syntax.LogSelectorExpr, start, end time.Time) (time.Time, time.Time, error)
  ```

- [ ] **Step 1: Write the failing tests** in `internal/querylimits/querier_test.go`. Use a recording stub `Store` (stores the request and `ctx.Deadline()` of each call) and real Loki overrides (`validation.Limits` with `RegisterFlags`, then mutate). The ctx carries `user.InjectOrgID(ctx, "t")`. Tests:
  - `TestSelectLogs_MatcherCap`: `MaxStreamsMatchersPerQuery = 2`, selector `{a="1",b="2",c="3"}` → error whose message is `max streams matchers per query exceeded, matchers-count > limit (3 > 2)` and HTTP code 400 (`httpgrpc.HTTPResponseFromError`); stub not called.
  - `TestSelectSamples_LookbackClamp`: `MaxQueryLookback = 1h`, range `[now-3h, now]` → stub receives start within 1 s of `now-1h`, end unchanged; the caller's `*logproto.SampleQueryRequest` still holds `now-3h`.
  - `TestSelectSamples_NoLengthCheck`: default limits (721h), range `[now-744h, now]` → no error, stub called with the same range.
  - `TestSelect_RangeEntirelyBeforeLookback`: `MaxQueryLookback = 1h`, range `[now-5h, now-4h]` → 400 error (Loki's `ErrQueryTooOld` text).
  - `TestSelect_NoDeadline`: `SelectLogs` and `SelectSamples` → stub sees no deadline.
  - `TestMetadata_DeadlineAndLength`: for `Label`, `Series`, `IndexStats`, `DetectedLabels`, each sub-test: `QueryTimeout = 5m` → stub sees a deadline within 5m ± 5 s of now; with range 800h → 400 error containing `the query time range exceeds the limit`; stub not called.
  - `TestVolume_DeadlineNoRangeCheck`: range 800h → no error, stub sees the request unchanged and a deadline.
  - `TestMetadata_DoesNotMutateRequest`: with `MaxQueryLookback = 1h`, the caller's `LabelRequest.Start` (a pointer) and `DetectedLabelsRequest.Start` are unchanged after the call; the stub received the clamped value.
  - `TestQuerier_NoTenant`: ctx without org ID → error from every method, stub not called.

- [ ] **Step 2: Run the tests to verify they fail**

Run: `go test ./internal/querylimits/ -run . -count=1`
Expected: FAIL (package does not compile: `Querier`/`Admit` undefined).

- [ ] **Step 3: Implement `Admit` in `admit.go`**: a copy of Loki's `pkg/querier/limits/validation.go` `ValidateQueryRequest` plus the lookback part of `ValidateQueryTimeRangeLimits`; modifications: takes the selector and range directly, no `max_query_length` check. Keep Loki's error messages verbatim (matcher-cap message and `util_validation.ErrQueryTooOld` with `httpgrpc.Errorf(http.StatusBadRequest, ...)`) and the debug log line of the lookback clamp.

- [ ] **Step 4: Implement `Querier` in `querier.go`**: copy header naming `pkg/querier/querier.go` `SingleTenantQuerier.SelectLogs`, `SelectSamples`, `Label`, `Series`, `IndexStats`, `Volume`, `DetectedLabels`; modifications: delegates to `Next`, no ingester/store split, no aggregated-metric check, clamps a copy of the request.
  - `SelectLogs`/`SelectSamples`: `p.LogSelector()`, `Admit`, then copy the pointed-to `QueryRequest`/`SampleQueryRequest` struct, set `Start`/`End` on the copy and pass that on. Do not add a deadline.
  - `Label`, `Series`, `IndexStats`, `DetectedLabels`: `querier_limits.ValidateQueryTimeRangeLimits` on a copy of the request (for `Label`, new `*time.Time` values, not writes through the caller's pointers), then `context.WithDeadline(ctx, time.Now().Add(QueryTimeout))`; `Series` uses `context.WithDeadlineCause(..., errors.New("query timeout reached"))` as Loki does. `IndexStats` takes `From`/`Through` (`model.Time`); convert with `.Time()` and back with `model.TimeFromUnixNano`.
  - `Volume`: deadline only.

- [ ] **Step 5: Run the tests to verify they pass**

Run: `go test ./internal/querylimits/ -count=1 -race`
Expected: PASS

- [ ] **Step 6: Commit**

```bash
git add internal/querylimits
git commit -m "feat: add querylimits, Loki's querier-layer admission"
```

---

### Task 2: Tier A applies the same admission

**Files:**
- Modify: `internal/pushdown/tiera.go` (struct `TierA`, `Exec` at line 74)
- Test: `internal/pushdown/tiera_test.go`

**Interfaces:**
- Consumes: `querylimits.Admit`, `querylimits.Limits` (Task 1).
- Produces: new field `TierA.Admission querylimits.Limits` (nil skips admission; only tests leave it nil). Task 3 sets it in `internal/server`.

- [ ] **Step 1: Write the failing tests** in `tiera_test.go` (follow the existing ClickHouse-backed setup of `TestTierA_WindowBoundaries`):
  - `TestTierA_AdmissionMatcherCap`: `Admission` with `MaxStreamsMatchersPerQuery = 1`, leaf `count_over_time({app="a",env="b"}[1m])` → `Exec` returns the 400 matcher-cap error (not `ErrFallback`).
  - `TestTierA_AdmissionLookbackFallsBack`: `MaxQueryLookback = 1h`, leaf over `[now-3h, now]` → `errors.Is(err, ErrFallback)`.
  - `TestTierA_AdmissionInLimit`: default limits, 720h range of `rate({app="a"}[1d])` → no error, and `TierALeaves` increases by 1.

- [ ] **Step 2: Run to verify they fail**

Run: `go test ./internal/pushdown/ -run 'TestTierA_Admission' -count=1`
Expected: FAIL (`Admission` field undefined).

- [ ] **Step 3: Implement** at the start of `Exec`, when `a.Admission != nil`: get the selector with `leaf.Selector()`. Compute the range the engine would read, as Loki's engine does for a range aggregation: start = `p.Start()` − range interval − offset, end = `p.End()` − offset. Use the inner `RangeAggregationExpr`'s `Left.Interval` and `Left.Offset`. Call `querylimits.Admit`. On error, return it. If the returned start is after the computed start, return `ErrFallback` (Tier B then clamps exactly as Loki).

- [ ] **Step 4: Run to verify they pass**

Run: `go test ./internal/pushdown/ -count=1 -race`
Expected: PASS (all existing pushdown tests too).

- [ ] **Step 5: Commit**

```bash
git add internal/pushdown/tiera.go internal/pushdown/tiera_test.go
git commit -m "feat: apply querier admission to Tier A leaves"
```

---

### Task 3: Every store read goes through querylimits

**Files:**
- Modify: `internal/server/server.go` (`newAPI`, lines 233–280), `internal/api/api.go` (`API.Q` type, line 31), `internal/api/index.go` (drop the `DetectedLabels` clamp, lines 37–47), `internal/patterns/patterns.go` (`Querier.Q` type, `Query` deadline), `internal/api/api_test.go` (fixture `newServerOpts`), `docs/divergences.md`, `CHANGELOG.md`
- Test: `internal/api/metadata_test.go`, `internal/api/lokicodec_test.go`, `internal/ruler/evaluator_test.go`, `internal/server/multitenant_fanout_test.go` (or a new `internal/server/limits_test.go`)

**Interfaces:**
- Consumes: `querylimits.Querier`, `querylimits.Store`, `TierA.Admission` (Tasks 1–2).
- Produces: `API.Q querylimits.Store` (was `*chstore.Querier`); `patterns.Querier.Q` typed as the interface `interface{ SelectLogs(context.Context, logql.SelectLogParams) (iter.EntryIterator, error) }` (or `logql.Querier`); `patterns.Querier.Limits` gains `QueryTimeout` — widen its type to an interface embedding `drain.Limits` and `QueryTimeout(context.Context, string) time.Duration`.

- [ ] **Step 1: Write the failing tests.**
  - `internal/api/metadata_test.go` `TestAPI_MetadataRejectsOverLongRange`: server from `newServerConn`; for `/loki/api/v1/labels`, `/loki/api/v1/label/app/values`, `/loki/api/v1/series?match={app="a"}`, `/loki/api/v1/index/stats?query={app="a"}`, `/loki/api/v1/detected_labels?query={app="a"}`, `/loki/api/v1/patterns?query={app="a"}` with `start` = now−800h, `end` = now → status 400 and body contains `the query time range exceeds the limit`. Patterns: the length check comes from the frontend-style check (see Step 3). `index/volume` with the same range → 200 (Loki has no range check there).
  - `TestAPI_PatternsMatcherCap`: `newServerConnWithLimits` with `MaxStreamsMatchersPerQuery = 1`, patterns query `{app="a",env="b"}` → 400 with the matcher-cap message.
  - `internal/ruler/evaluator_test.go` `TestEvaluator_MatcherCapFromQuerierLimits` (no `t.Parallel()`): engine = `api.NewPlainQuerier(logql.NewEngine(..., &querylimits.Querier{Next: &chstore.Querier{Conn: conn}, Limits: o}, o, ...))` with `MaxStreamsMatchersPerQuery = 2`. `Eval` of `count_over_time({a="1",b="2",c="3"}[1m])` → error containing `max streams matchers per query exceeded`.
  - Multi-tenant (Review Focus 1) in `internal/server`: build the API through `newAPI` with multi-tenant on and per-tenant overrides (tenant `a` lookback 1h, tenant `b` lookback 0). Write one line for each tenant 2h ago. `query_range` of `{app="x"}` over `[now-3h, now]` with `X-Scope-OrgID: a|b` returns only tenant `b`'s line.
  - Tail (Review Focus 3) in `internal/server`: with `QueryTimeout = 1s`, open a tail through `newAPI`'s `Tail` handler. Push a line after 2 s, and `require.Eventually` that the tail receives it.

- [ ] **Step 2: Run to verify they fail**

Run: `go test ./internal/api/ ./internal/ruler/ ./internal/server/ -run 'OverLongRange|PatternsMatcherCap|MatcherCapFromQuerierLimits|MultiTenantLookback|TailOutlivesQueryTimeout' -count=1`
Expected: FAIL (labels/series/index-stats/patterns answer 200; ruler query runs).

- [ ] **Step 3: Implement.**
  - `newAPI`: `limited := &querylimits.Querier{Next: q, Limits: limits}`. `storeQuerier` and `multitenant.Querier.Next` use `limited`. `API.Q = limited`. `Patterns: &patterns.Querier{Q: limited, ...}`. `TierA.Admission = limits`. Tail: live polls keep `q` (`&lhtail.Ingester{Q: q}`); the store argument of `tail.NewQuerier` (history read) becomes `limited`.
  - `internal/api/index.go`: `DetectedLabels` only checks the tenant and delegates; the clamp now lives in `querylimits`. Update the `tenantIndex` comment.
  - `internal/patterns/patterns.go` `Query`: before `SelectLogs`, set `context.WithDeadline(ctx, time.Now().Add(p.Limits.QueryTimeout(ctx, tenantID)))`. Also check `max_query_length` on `req.Start`/`req.End`: call `querier_limits.ValidateQueryTimeRangeLimits`, which Loki's query frontend applies to pattern requests (patterns run through `NewMetricTripperware` and its limits middleware, `pkg/querier/queryrange/roundtrip.go:290`). `limited.SelectLogs` itself does not check the length.
  - `internal/api/api_test.go` `newServerOpts`: wrap `q` in `querylimits.Querier` exactly as `newAPI` does, so the endpoint tests exercise the real wiring.
  - `docs/divergences.md` under `## Query`, add 2 entries:
    - `max_query_length` is checked on the request range at the API layer, not on each store read. A rule whose `[range]` window alone exceeds the limit is accepted, while Loki's ruler rejects it.
    - Streams with `__aggregated_metric__` or `__pattern__` are not hidden from non-Drilldown queries (Rúnakefli writes no such streams).
  - `CHANGELOG.md` `### Fixed`: `labels`, `label values`, `series`, `index/stats`, `index/volume`, `detected_labels` and `patterns` now apply `query_timeout` and Loki's query time-range limits. Rules and patterns also apply `max_streams_matchers_per_query` and `max_query_lookback`.

- [ ] **Step 4: Run to verify they pass**

Run: `go test ./internal/... -count=1 -race`
Expected: PASS

- [ ] **Step 5: Run the slower suites** (query code changed)

Run: `make test-cluster && make oracle-all && make oracle-cluster`
Expected: all PASS; no drop in Tier A leaf counts reported by the oracle.

- [ ] **Step 6: Commit**

```bash
git add internal docs/divergences.md CHANGELOG.md
git commit -m "fix: apply Loki's querier limits to every store read"
```

---

### Task 4: `compactor.delete_batch_size`

**Files:**
- Modify: `internal/config/config.go` (compactor struct line 78–80, defaults line 145–146, validation in `Load`), `internal/deletes/processor.go` (`Processor` struct, `ProcessDue` lines 59–111), `internal/server/server.go:114` (wiring), `docs/reference/configuration.md` (compactor table near line 201), `runakefli.example.yaml` (near line 77), `docs/divergences.md` (`## Delete requests`), `CHANGELOG.md`
- Test: `internal/config/config_test.go`, `internal/deletes/processor_test.go`

**Interfaces:**
- Produces: `config.Config.Compactor.DeleteBatchSize int` (`yaml:"delete_batch_size"`, default 70); `deletes.Processor.BatchSize int` (≤ 0 means no bound, for tests that leave it unset).

- [ ] **Step 1: Write the failing tests.**
  - `config_test.go`: default `DeleteBatchSize == 70`. `delete_batch_size: 5` loads as 5. `delete_batch_size: 0` and `-1` fail `Load` with an error that names `compactor.delete_batch_size`.
  - `processor_test.go` `TestProcessor_BatchSize`: `BatchSize: 2`, five due filter-and-delete requests with distinct `StartTime`s, created in reverse order of `StartTime`. Pass 1 marks the two with the earliest `StartTime` processed, pass 2 the next two, pass 3 the last.
  - `TestProcessor_BatchSizeIgnoresSkipped`: `BatchSize: 1`. Three filter-only requests with the earliest `StartTime`s, then one filter-and-delete request. One pass processes the filter-and-delete request.
  - `TestProcessor_BatchSizeLogsTruncation`: with a logfmt logger into a buffer, the pass from the first test logs `Processing 2 of 5 delete requests. More requests will be processed in subsequent compactions`.

- [ ] **Step 2: Run to verify they fail**

Run: `go test ./internal/config/ ./internal/deletes/ -run 'BatchSize|DeleteBatch' -count=1`
Expected: FAIL (field undefined).

- [ ] **Step 3: Implement.**
  - Config: the field, the default 70, and validation `> 0`.
  - `ProcessDue`: after `Unprocessed`, sort with `slices.SortStableFunc` by `StartTime`, then `RequestID`. Count a request when `process` is attempted. Before attempting the next request, stop when `BatchSize > 0 && count == BatchSize`. Log the truncation at info level with Loki's message, where the total is the number of requests that are due and to be applied. Keep the copy header current: the ordering and the message come from `delete_requests_manager.go` (`filteredSortedDeleteRequests` and `logBatchTruncation`).
  - Wire `BatchSize: cfg.Compactor.DeleteBatchSize` in `server.go`.
  - Docs:
    - Add a row `compactor.delete_batch_size | int | 70 | The maximum number of delete requests that one processor run applies. The other requests wait for the next run.` to `configuration.md`.
    - Add a commented line `#   delete_batch_size: 70` to the example config.
    - Add a divergence entry: Loki counts shards of at most `delete_max_interval` for requests with line filters. Rúnakefli stores requests unsharded and counts requests.
    - Add to `CHANGELOG.md` `### Added`: "`compactor.delete_batch_size` (Loki's key, default 70) limits the delete requests one processor run applies."

- [ ] **Step 4: Run to verify they pass**

Run: `go test ./internal/config/ ./internal/deletes/ ./internal/server/ -count=1 -race`
Expected: PASS

- [ ] **Step 5: Commit**

```bash
git add internal docs runakefli.example.yaml CHANGELOG.md
git commit -m "feat: bound delete processing per run with compactor.delete_batch_size"
```

---

### Task 5: Startup warnings for migrate and skip-verify

**Files:**
- Modify: `internal/server/transport.go`, `internal/server/server.go` (`MigrateSchema`, line 218), `CHANGELOG.md`
- Test: `internal/server/transport_test.go`

**Interfaces:**
- Produces: `warnInsecureTransport(logger log.Logger, cfg *config.Config)`. It replaces `warnCleartextTransport` and does both checks. The call sites in `Run` (line 71) and `MigrateSchema` use it.

- [ ] **Step 1: Write the failing tests** in `transport_test.go` (keep the existing cleartext cases, renamed to the new function):
  - TLS enabled and `InsecureSkipVerify: true` → output contains `insecure_skip_verify`. With TLS enabled and verification on → empty output.
  - `TestMigrateSchemaWarnsCleartext`: `MigrateSchema` with `Addr: ["192.0.2.1:9000"]` and a ctx that is already cancelled. The call returns an error and the log contains `not encrypted`.

- [ ] **Step 2: Run to verify they fail**

Run: `go test ./internal/server/ -run 'Warn|MigrateSchemaWarns' -count=1`
Expected: FAIL

- [ ] **Step 3: Implement.** Rename the function and add the skip-verify branch. The warning message is `clickhouse TLS certificate verification is disabled (insecure_skip_verify); use only for development`. Call the function at the start of `MigrateSchema`. Add to `CHANGELOG.md` `### Fixed`: "`-schema.migrate` now warns about a cleartext ClickHouse transport, and every start warns when `clickhouse.tls.insecure_skip_verify` is on."

- [ ] **Step 4: Run to verify they pass**

Run: `go test ./internal/server/ -count=1 -race`
Expected: PASS

- [ ] **Step 5: Commit**

```bash
git add internal/server CHANGELOG.md
git commit -m "fix: warn about insecure ClickHouse transport in migrate and with skip-verify"
```

---

### Task 6: Documentation corrections

**Files:**
- Modify: `docs/reference/http-api.md:95`, `docs/divergences.md:46`

- [ ] **Step 1:** In `http-api.md`, set the Auth column of `GET /loki/api/v1/status/buildinfo` to `no`. Check the other routes in the table that `internal/api/api.go` registers without `a.tenant` (`/ready`, `format_query`, `/metrics`) and correct any that are wrong.
- [ ] **Step 2:** In the "After a delete" item of `divergences.md`, add `series`, `labels` and `label/{name}/values` to the list of endpoints that ignore deletes. Rewrite the sentence to ASD-STE100.
- [ ] **Step 3:** `make check` → PASS.
- [ ] **Step 4: Commit**

```bash
git add docs
git commit -m "docs: correct buildinfo auth and the endpoints that ignore deletes"
```

---

### Task 7: Final verification

- [ ] **Step 1:** `make check` → PASS, coverage ≥ 85 % and not lower than on `main`.
- [ ] **Step 2:** `make test-cluster && make oracle-all && make oracle-cluster` → PASS.
- [ ] **Step 3:** `make soak`. The query path changed, so compare goroutine and heap profiles with `main`. There must be no growth, because every new `WithDeadline` has its `cancel` deferred.
- [ ] **Step 4:** `git log --oneline main..` shows the spec commit and Tasks 1–6. Each commit that has a user-visible change also has its `CHANGELOG.md` line.
