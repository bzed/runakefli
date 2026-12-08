# Security audit run-2 fixes: design

Date: 2026-12-07. Source: `~/security-audit-skill/runakefli/run-2` (audit of
`4163626`, release 1.2.0), verified by hand against runakefli and Loki
`acaa752c17c1`.

## Intent

The run-2 audit was produced by a weaker model. Its findings were checked
against the code and against Loki at the pinned commit. Three real gaps and a
handful of small hardening items survived. All of them are places where
runakefli behaves *less safely than Loki*; the goal is to move runakefli back
onto Loki's behaviour, reusing Loki's code, not to invent new controls.

### Verified findings

1. **Querier-layer limits are missing.** Loki's `SingleTenantQuerier`
   (`pkg/querier/querier.go`) applies, per tenant:
   - `SelectLogs` / `SelectSamples`: `querier_limits.ValidateQueryRequest`
     (`max_streams_matchers_per_query`, then `ValidateQueryTimeRangeLimits`:
     `max_query_lookback` clamp and `max_query_length` check) — lines 220–225, 298.
   - `Label`, `Series`, `IndexStats`: `ValidateQueryTimeRangeLimits` and a
     `context.WithDeadline(QueryTimeout)` — lines 448–468, 522–534, 670–688.
   - `Volume`: `QueryTimeout` deadline only, no range clamp — line 766.
   - `DetectedLabels`: deadline and `ValidateQueryTimeRangeLimits` — lines 836–849.

   runakefli replaced that querier with `chstore.Querier`, which applies none
   of it. Only `detected_labels` gets the range clamp
   (`internal/api/index.go:43`), and only the API query handlers get
   `checkQuery` (`internal/api/query.go:34,73`). Consequences:
   - `labels`, `label/{name}/values`, `series`, `index/stats`, `index/volume`,
     `index/volume_range`, `detected_labels` and `patterns` run with no
     `query_timeout` and (except detected_labels) no range clamp; the HTTP
     write timeout is the only bound.
   - `patterns` calls `chstore.Querier.SelectLogs` directly
     (`internal/patterns/patterns.go:85`) — no validation, no deadline.
     In Loki the store-pattern path runs through the engine and
     `SingleTenantQuerier.SelectLogs`.
   - The ruler (`internal/ruler/evaluator.go`) runs stored rules through the
     engine with no matcher cap or lookback/length check; in Loki these come
     from `SingleTenantQuerier.SelectLogs/SelectSamples`.
   None of this is recorded in `docs/divergences.md`.

2. **Delete processing has no per-pass bound.** Loki's
   `DeleteRequestsManager` processes at most `compactor.delete_batch_size`
   (default 70) requests per compaction cycle
   (`pkg/compactor/config.go:61`, `delete_requests_manager.go:379`).
   runakefli's `Processor.ProcessDue` (`internal/deletes/processor.go:59`)
   drains every due request in one pass.

   Rejected parts of the audit's remedy: a per-tenant submission quota and
   pruning of processed `delete_requests` rows. Loki has neither; adding them
   would create divergences for no gain over Loki.

3. **Hardening items (confirmed in source).**
   - `-schema.migrate` (`server.MigrateSchema`, `internal/server/server.go:218`)
     does not call `warnCleartextTransport`; `Run` does (`server.go:71`).
   - `clickhouse.tls.insecure_skip_verify: true` produces no startup warning.
   - `docs/reference/http-api.md:95` marks `GET /loki/api/v1/status/buildinfo`
     as Auth=yes; the route has no tenant wrapper (`internal/api/api.go:129`),
     as in Loki.
   - `docs/divergences.md:46` ("After a delete") lists four surfaces that
     ignore deletes; `series`, `labels` and `label/{name}/values` read the same
     streams registry and also ignore them.

## Goals

- Every query path — HTTP endpoints, patterns, ruler, multi-tenant fan-out —
  gets the same querier-layer limits Loki applies, from one place.
- Delete processing per pass is bounded by Loki's `delete_batch_size`.
- The four hardening items are fixed.

## Non-goals

- Per-tenant delete submission quotas; pruning of `delete_requests`.
- Changing `/ready`'s error body (Loki also returns error text).
- Dependabot `gomod` (would fight the pinned Loki commit).
- Docker config changes (`register_instrumentation`), digest pinning, symlink
  handling in `checkWALDir`, metric-label cardinality — all Loki parity or out
  of scope.
- Bumping `LOKI_COMMIT`.
- A row-count check in `migrateTable` (audit hardening note). Dropped after
  review: `logs`/`streams` are ReplacingMergeTree and `stream_stats_hourly`
  is AggregatingMergeTree, so `optimize_on_insert`, background merges and
  replicated insert deduplication can legitimately make the copy smaller than
  the source. Any equality check would refuse valid migrations, and a
  "copied ≤ source" check cannot detect the lost-write case it was meant for.
- `querier_limits.ValidateAggregatedMetricQuery` (Loki's `SelectLogs`
  hides `__aggregated_metric__`/`__pattern__` streams unless the request
  comes from Logs Drilldown). runakefli has no pattern ingester, does not
  propagate the Drilldown marker into the context, and such streams exist only
  if a client pushed them. Copying the check would change results today for
  no protection gain. Recorded as a divergence instead.

## Anti-goals

- Query results change for requests that are within limits. In particular,
  Tier A push-down must return exactly what it returns today when no limit
  applies.
- A per-tenant limit or deadline leaks into another tenant's sub-request in a
  multi-tenant fan-out.
- Tail live polls get a query deadline (a tail lives up to 1 h).
- New error messages where Loki has one: use Loki's strings (they come for free
  by calling Loki's functions).

## Constraints

`AGENTS.md` applies in full: TDD, `make check`, coverage ≥ 85 %, copy headers
for code copied from Loki, `docs/divergences.md` and `CHANGELOG.md` in the
same commit, Loki's exact keys and messages, `make test-cluster` and the
oracle (`make oracle-all`, `make oracle-cluster`) because query, delete and
SQL code changes.

## Approaches considered

- **A — Loki-shaped limits querier (chosen).** One wrapper type around
  `chstore.Querier` that does what `SingleTenantQuerier` does before
  delegating, wired under everything that reads the store. Mirrors Loki's
  layering, reuses Loki's validation functions, covers the ruler and patterns
  automatically, and new endpoints inherit it.
- **B — per-endpoint checks in `internal/api`** (extend `checkQuery`). Smaller,
  but the ruler stays unprotected (it never passes through `internal/api`) and
  each future endpoint must remember the check.

The user picked A. All three parts go into one design and one branch.

## Design

### Part 1: limits querier

**New package `internal/querylimits`** (one responsibility: Loki's
querier-layer admission). Type `Querier` with fields `Next` (the store
querier — an interface with `chstore.Querier`'s public method set:
`SelectLogs`, `SelectSamples`, `Label`, `Series`, `IndexStats`, `Volume`,
`DetectedLabels`) and `Limits` (Loki's `querier_limits.Limits`, satisfied by
`*validation.Overrides`). It implements the same method set, so it drops in
wherever `*chstore.Querier` is used today.

Per method, copied from Loki's `SingleTenantQuerier` (copy header naming
`pkg/querier/querier.go` and the methods, modifications: delegates to `Next`
instead of ingester/store split):

| Method | Range check | Deadline |
|---|---|---|
| `SelectLogs`, `SelectSamples` | matcher cap + `max_query_lookback` clamp from `querier_limits.ValidateQueryRequest`, **without** its `max_query_length` check (see below); clamped start/end written into a copy of the params | none (Loki's engine `Eval` already applies `QueryTimeout`) |
| `Label`, `Series`, `IndexStats` | `ValidateQueryTimeRangeLimits` | `QueryTimeout` deadline |
| `Volume` | none (as Loki) | `QueryTimeout` deadline |
| `DetectedLabels` | `ValidateQueryTimeRangeLimits` | `QueryTimeout` deadline |

**Why `SelectLogs`/`SelectSamples` skip `max_query_length`.** In Loki the
query frontend checks `max_query_length` on the request range, then splits
the query into pieces of about one day, so the querier's
`ValidateQueryRequest` (which sees the range *plus* the `[range]` window)
only ever checks short pieces. runakefli splits only Tier B metric range
queries, and only with `split_queries_by_interval` set; Tier A leaves,
instant queries and unsplit setups reach this layer with the full range. A
full `ValidateQueryRequest` there would reject in-limit queries (720h of
`rate(...[1d])` becomes 744h > 721h). So this layer copies
`ValidateQueryRequest` with the length check removed (copy header naming
`pkg/querier/limits/validation.go` `ValidateQueryRequest` and
`ValidateQueryTimeRangeLimits`, modification: no `max_query_length`).
`max_query_length` stays where Loki's frontend applies it: `checkQuery`
for the HTTP query endpoints. Residual difference: a rule whose `[range]`
window alone exceeds `max_query_length` is rejected by Loki's ruler and not
by runakefli. Recorded in `docs/divergences.md`. The metadata methods
(`Label`, `Series`, `IndexStats`, `DetectedLabels`) keep the full
`ValidateQueryTimeRangeLimits`, length check included. Their range has no
window added and is the range Loki's frontend checks too.

Rules:

- The tenant comes from `tenant.TenantID(ctx)` (single tenant; multi-tenant
  fan-out happens above this layer, as in Loki's `MultiTenantQuerier`).
- The wrapper never mutates the caller's request; it clamps a shallow copy.
  (`internal/api/index.go` copies `DetectedLabelsRequest` today for exactly
  this reason; that clamp moves into the wrapper and is removed there.)
- `Series` uses `WithDeadlineCause(..., errors.New("query timeout reached"))`
  as Loki does; the others use `WithDeadline`.

**Wiring (`internal/server/server.go` `newAPI`):**

```
q        := &chstore.Querier{...}               // unchanged
limited  := &querylimits.Querier{Next: q, Limits: limits}
store    := limited, or &multitenant.Querier{Next: limited} when multi-tenant
tierB    := logql.NewEngine(..., store, ...)    // engine, splitter, ruler
API.Q    := limited                             // index/drilldown endpoints
API.Meta := multitenant over limited (when enabled)
Patterns := &patterns.Querier{Q: limited, ...}
```

`API.Q` changes from `*chstore.Querier` to an interface with the methods the
API uses. `newAPI` still returns the raw `*chstore.Querier` for callers that
need it (cache warmers, tail live polls).

**Patterns.** With `Q: limited`, `patterns.Query`'s `SelectLogs` gets
`ValidateQueryRequest`. In Loki the store-pattern path also runs under the
engine's `QueryTimeout` deadline, so `patterns.Query` sets
`context.WithDeadline(QueryTimeout)` for the tenant before reading.

**Tier A.** `TierA.Exec` builds SQL directly and never calls
`SelectSamples`, so it must apply the same admission. Before executing a leaf
it calls the same validation function as the wrapper's `SelectSamples`
(matcher cap + lookback clamp, no length check) on the leaf's sample params
(same tenant, same limits):
- validation error → return it (same error the Tier B path would return);
- the range would be clamped by `max_query_lookback` → return `ErrFallback`,
  so the leaf runs on Tier B, where the wrapper clamps exactly as Loki does.
  This keeps Tier A's results identical to Tier B's for clamped queries
  without re-implementing clamping in SQL. (Builder's call; recorded here.)

**Ruler.** No ruler change. The ruler runs `a.Queries` (the pushdown engine),
whose Tier B reads `store` (now limited) and whose Tier A validates itself.

**Tail.** Live polls keep the raw `chstore.Querier` (no deadline; Loki's live
path is the ingester, which has none). The 1 h history read at tail start —
in Loki served by `SingleTenantQuerier.SelectLogs` — uses `limited`. If the
tail wiring makes that split awkward, keep tail on the raw querier and record
the difference in `docs/divergences.md`.

**API layer.** `checkQuery` stays: it is Loki's query-frontend layer (entry
limit, required labels, lookback/length for the HTTP query endpoints), which
runs in addition to the querier layer in Loki too.

**Divergences.** After the change, metadata endpoints match Loki. Any
residual difference found during the work (for example tail history) goes into
`docs/divergences.md`.

### Part 2: delete batch size

- New config key `compactor.delete_batch_size` (int, default 70, Loki's
  key, flag text and default from `pkg/compactor/config.go:61`).
  Validation: must be > 0 (Loki treats it as a positive count).
- `Processor` gets `BatchSize int`. In `ProcessDue`, due requests are
  sorted by `StartTime` as Loki does (`delete_requests_manager.go:408`),
  with `RequestID` as a stable tie-break. A request counts against the batch
  once `process` is attempted for it. Requests skipped for the cancel
  period, a filter-only/disabled tenant or an unparseable mode do not count.
  When the count reaches `BatchSize`, stop and log Loki's truncation message
  (`logBatchTruncation` wording). The remainder waits for the next pass.
- Failed requests still count, and runakefli's per-request fault isolation
  stays as it is. Loki aborts the whole batch on the first error, so a
  failing request blocks at least as much there.
- Unit difference, recorded under "Delete requests" in `docs/divergences.md`:
  Loki stores line-filter requests as shards of at most `delete_max_interval`
  and counts shards. runakefli stores requests unsharded (`handler.go:126`)
  and counts requests.
- Wire from config in `internal/server`.
- Docs: `docs/reference/configuration.md` (compactor table), commented line
  in `runakefli.example.yaml`.

### Part 3: hardening

1. `MigrateSchema` calls `warnCleartextTransport(logger, cfg)` before
   opening the admin connection.
2. `warnCleartextTransport` (or a sibling called at the same two places)
   warns when `clickhouse.tls.enabled` and `insecure_skip_verify` are both
   true: "clickhouse TLS certificate verification is disabled
   (insecure_skip_verify); use only for development". No Loki equivalent
   exists, so the wording is ours.
3. `docs/reference/http-api.md`: `buildinfo` Auth=no.
4. `docs/divergences.md` "After a delete": add `series`, `labels` and
   `label/{name}/values`.

## Tests (written first)

- `internal/querylimits`: per method, a stub `Next` records the request it
  receives. Cases: over-cap matchers rejected with Loki's 400 message; range
  beyond `max_query_lookback` clamped; range beyond `max_query_length`
  rejected; `QueryTimeout` deadline present on the context `Next` sees for
  the five metadata methods and absent for `SelectLogs/SelectSamples`; the
  caller's request is not mutated; a 720h range of `rate(...[1d])` passes
  `SelectSamples` (no length check at this layer).
- Multi-tenant: two tenants with different lookbacks; each sub-request is
  clamped with its own tenant's limit.
- Ruler: `Evaluator.Eval` with a 1200-matcher selector through a real
  pushdown engine over the limits querier returns the matcher-cap error
  (no `t.Parallel()`).
- Tier A: a leaf over the matcher cap returns the error; a leaf whose range
  is clamped returns `ErrFallback`; an in-limit leaf is unaffected.
- Patterns: over-cap and out-of-range requests rejected; deadline present.
- Endpoint tests in `internal/api` for labels, series, index/stats,
  index/volume and patterns: over-length range → 400 with Loki's message.
- Deletes: with `BatchSize: 2` and five due requests, one pass processes the
  two with the earliest `StartTime`, the next pass the next two; skipped (filter-only) requests do
  not use the batch.
- Hardening: migrate logs the cleartext warning; the skip-verify warning
  fires.
- Oracle and cluster suites must stay green; Tier A coverage counters
  (`TierALeaves`) must not drop for in-limit oracle queries.

## Commits

One branch (`fix/security-audit-run2`), one commit per logical change:
1. `fix:` limits querier + wiring + Tier A + patterns + divergences + changelog.
2. `feat:` `compactor.delete_batch_size` + docs + changelog.
3. `fix:` migrate cleartext warning + skip-verify warning + changelog.
4. `docs:` buildinfo auth column, "After a delete" list.

## Left to the builder

- Exact interface names and where the store-querier interface lives
  (`internal/querylimits` or `internal/chstore`).
- How `TierA.Exec` builds `logql.QueryParams` for `ValidateQueryRequest`
  from the leaf.
- The tail history split (see Part 1, Tail).

## Calls made during the builder check (not discussed with the user)

- No `max_query_length` check in `SelectLogs`/`SelectSamples` (reason
  above). One residual ruler divergence is recorded.
- `ValidateAggregatedMetricQuery` not copied. Recorded as a divergence.
- `migrateTable` row-count check dropped (see Non-goals).
- Delete batch: Loki's `StartTime` order. Counts requests, not shards.
  Failures count against the batch.
