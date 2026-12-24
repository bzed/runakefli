# Changelog

All notable changes to Rúnakefli (until 0.14.0 named lokihouse) are recorded here, in the format of
[Keep a Changelog](https://keepachangelog.com/en/1.1.0/). The Debian package
changelog (`debian/changelog`) carries the same releases.

## [Unreleased]

### Changed

- Pinned Loki commit bumped from `acaa752c` to `b1ac93d2` (2026-12-23). Inherited from Loki: a leading literal in a `|>` or `!>` pattern filter matches only at the start of the line, so `|> "foo <_>"` no longer matches `prefix foo bar`; `start`, `end` and `time` before 1970 or after 2262-01-01 are rejected with 400; a renamed key (`<name>_extracted`) in `json`, `logfmt` and `unpack` no longer replaces a value that is already written, and `unpack` keeps the first of two equal keys; the series limit error no longer suggests `topk()`; the ruler restores alert state with concurrent queries for each tenant.
- **Check pending delete requests before the upgrade.** The new pattern filter rule also applies to delete requests that are stored but not processed. A pending request with `!>` and a leading literal can delete lines that the old version keeps, and these lines cannot be restored. A pending request with `|>` can keep lines that the old version deletes. Cancel such requests before the upgrade, or let the old version process them first.
- New `limits_config.max_query_intermediate_series` (Loki's key, experimental, default `0` = no limit) limits the series that a metric query holds during its evaluation. It does not apply to queries that ClickHouse aggregates; see the divergences list.
- Level detection follows Loki: `trc`, `dbg`, `inf`, `wrn` and `ftl` in a log line set `detected_level`, and the one-letter OTLP severity texts `D`, `I`, `W`, `E` and `C` are normalized to `debug`, `info`, `warn`, `error` and `critical`.

### Fixed

- `/loki/api/v1/series` no longer returns the labels `__stream_shard__` and `__time_shard__`, as in Loki. Series that differ only in these labels are returned once.

## [1.3.1] - 2026-12-24

Security release: Rúnakefli is built with Go 1.27.5 and `golang.org/x/net` v0.64.0, which fix six published advisories. There is no change to configuration or behaviour.

### Changed

- Built with Go 1.27.5 (security fixes). It fixes six Go standard library advisories in `net/http`, `encoding/json`, `mime/multipart` and `net/http/internal/http2`: GO-2026-7037, GO-2026-7038, GO-2026-7039, GO-2026-7049, GO-2026-7051 and GO-2026-7052.
- Bumped `golang.org/x/net` from v0.63.0 to v0.64.0, which fixes GO-2026-7051 (excessive CPU consumption in IDNA processing of hostnames) in the proxy configuration code path. The pinned Loki commit uses v0.63.0; the two versions are API compatible, so Loki's code behaves the same.

## [1.3.0] - 2026-12-08

Security release: the findings of the December audit are fixed. The metadata endpoints and `patterns` now apply `query_timeout` and, except `index/volume`, Loki's query time-range limits; stored rules apply `max_streams_matchers_per_query` and `max_query_lookback`; each tenant of a multi-tenant query is read with its own limits. The delete processor is bounded by `compactor.delete_batch_size`, and insecure ClickHouse transports are warned about. `labels` and `label/{name}/values` now honour `start`, `end` and `since`.

### Added

- `compactor.delete_batch_size` (Loki's key, default `70`) limits the number of delete requests that one processor run applies; the other requests wait for the next run.

### Fixed

- The `labels`, `label values`, `series`, `index/stats`, `detected_labels` and `patterns` endpoints now apply `query_timeout` and Loki's query time-range limits. `index/volume` now applies `query_timeout`; Loki has no range limit there.
- Each tenant's store read in a multi-tenant query now uses that tenant's own limits. Stored rules and patterns now apply `max_streams_matchers_per_query` and `max_query_lookback`; patterns also apply `max_query_length` and `query_timeout`.
- `labels` and `label/{name}/values` now honour the `start`, `end` and `since` parameters.
- `-schema.migrate` now warns about a cleartext ClickHouse transport, and a start warns when `clickhouse.tls.insecure_skip_verify` and `clickhouse.tls.enabled` are both on.

### Changed

- Documentation standard: written documentation (`README.md`, `CONTRIBUTING.md`, `SECURITY.md`, the man page, the docs site) now follows the ASD-STE100 standard (Simplified Technical English) to 80 %, and the rule is recorded in `AGENTS.md`. The pages were corrected to follow it: long sentences were split, verb tense and voice made consistent, and vague quantity words replaced with numbers or `approximately`. No content changed.

## [1.2.0] - 2026-11-22

Security release: the five issues of the second November audit (#37–#41) are fixed — OTLP ingest works, `filter-only` deletes no longer remove rows, push decoding is bounded by `distributor.max_inflight_bytes` and `max_push_size`, the tail limit is per tenant, and with auth disabled clients can no longer pick a tenant. **Behaviour change:** with `auth_enabled: false`, `X-Scope-OrgID` is now ignored and everything goes to tenant `fake`; setups that relied on the header must set `auth_enabled: true`.

### Fixed

- `POST /otlp/v1/logs` no longer aborts the connection on every request with log records; OTLP ingest works (#41).
- `deletion_mode: filter-only` no longer physically deletes rows; only `filter-and-delete` tenants' requests are applied by the processor (#38).
- Pushes are bounded: new `distributor.max_inflight_bytes` (Loki's key) refuses pushes with 503 while too many bytes are in flight, and the decompressed body is capped by `limits_config.max_push_size` instead of 5 GiB (#39).
- `max_concurrent_tail_requests` is enforced per tenant; one tenant's tails no longer block every other tenant's (#40).
- With `auth_enabled: false`, `X-Scope-OrgID` is ignored and every request uses tenant `fake`, as in Loki, so clients can no longer select a tenant; a client that relied on the header must set `auth_enabled: true` (#37).

## [1.1.0] - 2026-11-22

Security release: the three confirmed issues of the November audit (#42, #44, #45) are fixed — the index and drilldown endpoints fan out per tenant again, the release workflow can no longer run signing-key scripts from an unreviewed tag, and the ClickHouse transport can be encrypted.

### Added

- `clickhouse.tls` (`enabled`, `ca_file`, `cert_file`, `key_file`, `server_name`, `insecure_skip_verify`): the native ClickHouse connection can now use TLS (e.g. native-TLS servers and ClickHouse Cloud's port 9440), with the material read and validated at startup like `password_file`. Rúnakefli also warns at startup when TLS is off and `clickhouse.addr` names a non-loopback address. Until now the transport was cleartext-only (#45).

### Changed

- The apt repository is signed with a new Ed25519 key, `runakefli archive signing key <bernd@bzed.de>` (fingerprint `6560 068E B9BB AB40 9577  ABDD 5862 6C8A 9047 C0E9`), replacing the `lokihouse` key of the first release; its private part lives as an environment secret of the `apt-signing` GitHub environment and in the maintainer's password store only (#44). Users must re-install the keyring per the [install instructions](https://runakefli.app/install/), or `apt` reports an unknown signature.
- New divergences recorded from validating the tail delete path (#46): live tail polls hide lines covered by pending deletes, where Loki's live tail streams them unfiltered (Rúnakefli is stricter), and a failed delete-requests fetch fails the query or tail instead of Loki's serve-unfiltered.
- CI: the `docs` workflow mirrors the site to S3 with `rclone` instead of `s3cmd`. Only files whose content changed are uploaded (the apt packages already in the bucket are skipped), uploads are single requests instead of multipart, and requests that the store answers with 503 are retried with a backoff for several minutes, so a Backblaze hiccup no longer fails the job.
- CI: the `docs` workflow copies the site to S3 on releases only. A push to `main` still publishes to GitHub Pages, but no longer uploads to the bucket or deletes stale objects there.
- CI: the `docs.yml` `build` and `apt` jobs check out `main` instead of whatever commit a `v*` tag points at (a release therefore publishes the docs of `main`), and the `apt` job (which imports the archive signing key) runs under the new `apt-signing` environment, which can hold the signing key as an environment secret and gate it with deployment rules and reviewers; `APT_GPG_PRIVATE_KEY` is no longer a required `workflow_call` secret (#44).

### Fixed

- The index and drilldown endpoints (`index/stats`, `index/volume`, `index/volume_range`, `detected_labels`, `patterns`) now fan out per tenant with `query.querier.multi_tenant_queries_enabled: true`, as documented since 0.7.0. The server wiring was missing, so they answered `multiple org IDs present` (500) even with the flag on (#42).
- CI: the `docs` workflow's `s3` job failed on every run because rclone sends `X-Amz-Acl: private`, which Backblaze B2 (the bucket behind `runakefli.app`) rejects with `InvalidArgument: Unsupported value for canned acl 'private'`. Ubuntu 24.04 ships rclone 1.60.1, which cannot be told to omit that header, so the job now installs a pinned rclone (v1.76.0, SHA-256 verified) and sets `RCLONE_CONFIG_S3_ACL=` so no `X-Amz-Acl` header is sent.

## [1.0.0] - 2026-11-21

First stable release: Rúnakefli is tested in production.

### Changed

- The documentation no longer calls Rúnakefli a release candidate: it is tested in production.

### Fixed

- Blocked ingestion (`block_ingestion_until`) with a status code other than 200 no longer stops at the first stream and answers 400: every stream of the push is counted under `blocked_ingestion` and dropped, and the push is answered with `block_ingestion_status_code` (default 260), as in Loki. A 400 from other validation errors in the same push takes precedence.
- `loki_discarded_samples_total` and `loki_discarded_bytes_total` carry the stream's `retention_hours` on every discard path (missing enforced labels, blocked ingestion, rate limit, too many partitions, per-entry discards), not only for label validation, as in Loki.

## [0.16.0] - 2026-11-21

### Changed

- Built with Go 1.27.4 (security fixes).
- CI: the nightly soak judges heap growth by the lower-quartile idle floor, so transient in-flight query buffers no longer fail it.
- Pinned Loki commit bumped from `39c256e5` to `acaa752c` (2026-11-20). Inherited from Loki: `stddev_over_time` and `stdvar_over_time` use Kahan summation (results can differ in the last digits); nanosecond offsets (`offset 1ns`) are evaluated correctly; an error in an `ip()` label filter drops the line; `$.field` in `line_format` and `label_format` is extracted; `logfmt` values are kept after a renamed key; leading empty operands of a line-filter chain are ignored; `/format_query` keeps empty groupings and rejects stray characters with 400; query `stats` no longer carry `cache.logResult` and `cache.taskResult`; the histogram functions (`histogram_over_time`, `histogram_quantile` over it) answer 400 "histogram functions are experimental and not enabled", as Loki does, because Loki does not evaluate them yet. Loki removed `limits_config.max_chunks_per_query` (`-store.query-chunk-limit`); Rúnakefli never used it, and `limits_config` ignores unknown keys, so a configuration that still has it keeps working.
- The divergences list now records the Loki settings and endpoints Rúnakefli does not implement: the `distributor` and `querier` blocks, `limits_config` keys that are accepted but not enforced (`max_query_bytes_read`, `max_querier_bytes_read`, `metric_aggregation_enabled`, per-policy `chunk_idle_period` and `limits_service_streams_expiry`, data-object keys), that the histogram functions cannot be enabled, and that `/config` and `/loki/api/v1/exposed-config` are not served.

### Fixed

- A stream rejected for its labels (too many label names, a label name or value over the limit, a duplicate label, a missing enforced label, ingestion blocked with status 200) was answered with 400 but still written to ClickHouse. It is now dropped as a whole, as in Loki; the other streams of the push are stored.
- `/labels` and `/detected_labels` leave out Loki's internal labels (`__aggregated_metric__`, `__pattern__`, `__time_shard__`, `__stream_shard__`), as Loki does; the label values endpoint still serves their values.
- A push rejected for invalid labels counts its samples and bytes once, under the specific reason (`max_label_names_per_series`, `label_name_too_long`, `label_value_too_long`, `duplicate_label_names`, `missing_labels`), in `loki_discarded_samples_total` and `loki_discarded_bytes_total`; it was also counted a second time under `invalid_labels` (Loki fixed the same double count in #26317).
- Range queries with an offset that is not a whole number of milliseconds (for example `count_over_time({app="web"}[5m] offset 1ns)`) returned an empty result when pushed down to ClickHouse; the output timestamps were a millisecond early. They now match Loki.

## [0.15.0] - 2026-11-02

### Added

- CI: the `docs` workflow mirrors the published site (docs and apt repository) to an S3 bucket and deletes stale objects (secrets `S3_ENDPOINT`, `S3_BUCKET`, `S3_ACCESS_KEY_ID`, `S3_SECRET_ACCESS_KEY`).
- The Debian package `runakefli` breaks, conflicts with and replaces the old `lokihouse` package. The apt repository no longer carries the old package: the `trixie` suite holds `runakefli` packages only, so it stays empty until the first release under the new name.

### Changed

- **Renamed from lokihouse to Rúnakefli (`runakefli`), as a precaution to avoid trademark issues** with Grafana Labs' Loki mark. Everything that carried the old name changes: the binary, the Debian package and systemd unit, the container image (`ghcr.io/bzed/runakefli`), the Go module (`github.com/bzed/runakefli`), the repository, the config file (`/etc/runakefli/runakefli.yaml`) and state directory (`/var/lib/runakefli`), the environment variables (`RUNAKEFLI_*`), the metric names (`runakefli_*`) and the default ClickHouse database (`runakefli`). Loki's own configuration keys, flags, metric names and error messages are unchanged. To upgrade: install the new package (it replaces `lokihouse`), copy your old config file, and either set `clickhouse.database: lokihouse` to keep using the existing database or migrate it; rule files under `/var/lib/lokihouse` are not moved.
- The documentation and the apt repository moved to <https://runakefli.app/> (the apt URI is now `https://runakefli.app/apt`, the signing key is unchanged).
- The website's landing page is rewritten from the README (features, speed, quick start, FAQ), with search and social metadata (Open Graph, JSON-LD, `robots.txt`, a social card, a description per page), a conservative petrol-blue light/dark theme with self-hosted Source fonts (no Google Fonts). The logo drops its purple for a dark petrol heart with Loki's orange-to-yellow accents. Loki and Grafana are now marked as trademarks of Grafana Labs, and ClickHouse as a registered trademark of ClickHouse, Inc., on first use in the README, the docs, the site footer, the package description and the social card; "Grafana Loki" is now just "Loki"; page titles, the Open Graph and Twitter tags and the social card do not name Loki (only the meta description and the page text do), and the badges no longer show the Grafana and ClickHouse logos. The Development page is part of the site; the per-phase status files are removed, and stale text in the operations and about pages is fixed.

## [0.14.0] - 2026-10-28

### Changed

- Log queries whose stream set is already known start reading lines while the stream lookup runs, instead of after it (about 2 ms less per query); new metric `lokihouse_query_stream_speculations_total`.

## [0.13.0] - 2026-10-28

### Added

- Metric range queries that run in lokihouse's own engine (`| unwrap`, `quantile_over_time`, parsers) are split by `split_queries_by_interval` (default `1h`) and the pieces are evaluated in parallel, up to `max_query_parallelism` per request and half of `clickhouse.max_open_conns` across requests; `split_queries_by_interval: 0` turns it off. The histogram `loki_query_frontend_partitions` counts the pieces.

### Changed

- Log queries whose lines are mostly dropped by filters evaluated in lokihouse (for example `| logfmt | status >= 500`) read ClickHouse in growing chunks (4× per chunk, up to 10 000 rows) instead of fixed chunks of the query limit, so they need fewer round trips.
- Queries look up a tenant's pending delete requests through Loki's delete-requests cache, refreshed every 5 minutes, instead of querying ClickHouse every time: as in Loki, a new or cancelled delete request can take up to 5 minutes to change query results.
- Log queries whose selector matches a single stream read ClickHouse in the part's physical order instead of sorting the range by timestamp; their pagination continues from the last row with a keyset predicate the primary key can prune. On a cluster, a single-stream log query is routed to the shard that owns the stream.
- Pinned Loki commit bumped from `bc196286` to `39c256e5` (2026-10-27). Inherited from Loki: `sum`, `avg`, `sum_over_time`, `avg_over_time` and unwrapped `rate`/`bytes_rate` use Kahan summation (results can differ in the last digits); `|~ "a .*(bb|cc)"` no longer misses lines such as `a x bb`; `|~ ".*"` counts as no filter; stream-first metric queries stop at the first pipeline error; a parser after `| drop name` keeps `name` instead of `name_extracted`. Push metrics and responses are unchanged.
- Line filters whose regex Loki reduces to literal substrings (`|~ "level=(warn|error)"`, `!~ "GET|POST"`, `|~ ".*error.*"`) run in ClickHouse as `LIKE` conditions instead of `match()`, as Loki evaluates them; they skip the regex engine and can use the line text index.

### Fixed

- Security: the debug log of a parsed push request strips line breaks from the request path and `User-Agent`, so a client cannot forge log lines (CodeQL `go/log-injection`).
- Metric queries with a `|=` or chain that has an empty operand, such as `count_over_time({app="web"} |= "" or "POST" [5m])`, counted every line instead of only those matching the non-empty operands. Like Loki, an empty operand is now ignored.

## [0.12.0] - 2026-10-24

### Changed

- Metric queries that run in lokihouse's own engine (e.g. `| unwrap`, `quantile_over_time`) let ClickHouse remove duplicate entries (`FINAL`) instead of lokihouse; much faster when retried pushes left duplicates in unmerged parts.
- Metric queries that run in lokihouse's own engine parse and extract samples on up to GOMAXPROCS cores per query.

## [0.11.0] - 2026-10-23

### Added

- Schema version 3: text indexes on structured-metadata keys and values (`sm_keys`, `sm_vals`) and the `line_ascii_escape` column.

### Changed

- **Breaking:** after upgrading, run `lokihouse -schema.migrate` once with every instance stopped. From version 2 it only alters `logs` (no copy, no extra disk space); a normal start against a version 2 database exits 1 and names the command. Existing data is not re-indexed.
- Case-insensitive line filters (`|~ "(?i)…"`, Grafana Logs Drilldown's search) use the ClickHouse text index.
- Log and metric queries that run in lokihouse's own engine read ClickHouse in time windows of at most 250 000 rows: metric queries with parsers (`| json`, `| logfmt`) no longer sort the whole range in ClickHouse memory.
- Metric queries (`count_over_time`, `rate`) pushed down to ClickHouse no longer read log lines unless the query needs bytes (`bytes_over_time`, `bytes_rate`).
- `sum` and `sum by` over `count_over_time`, `rate`, `bytes_over_time` and `bytes_rate` aggregate in ClickHouse by only the needed structured-metadata keys (large gains for logs with per-line metadata such as `trace_id`).
- Label filters on structured metadata before any parser (`{…} | trace_id="…"`) use the new metadata indexes.
- `count_over_time`, `rate`, `bytes_over_time` and `bytes_rate` with structured-metadata equality filters (`| level="warn"`) run in ClickHouse.
- Label equality filters after `| json` and `| logfmt` (`| json | level="error"`) use the ClickHouse text index.

### Fixed

- Queries whose selector matches more than about 13 000 streams no longer fail with `Max query size exceeded`.

## [0.10.0] - 2026-10-23

### Documentation

- `-schema.migrate` with the ClickHouse password in a systemd credential: run it with `systemd-run -p ImportCredential='lokihouse.*'` (install guide, manual page, README.Debian).
- New "ClickHouse user and grants" section: the privileges lokihouse and `-schema.migrate` need, on a single server and on a cluster.

## [0.9.0] - 2026-10-23

### Added

- Retention sweeper (`compactor.retention_enabled`, default `true` where Loki's is `false`): `retention_period` and `retention_stream` now apply to stored data every `compactor.compaction_interval`. New divergence: a Loki config with `retention_period` but without `retention_enabled` expires data on lokihouse.

### Changed

- A changed `retention_period` or `retention_stream` now applies to data that is already stored (it only affected new pushes before).
- **Breaking:** after upgrading from a release with schema version 1, run `lokihouse -schema.migrate` once, with every instance stopped; it needs free disk space for a copy of the largest table. A normal start against a version 1 database exits 1 and names the command.
- Schema version 2: `logs`, `streams` and `stream_stats_hourly` no longer carry `retention_days`, a TTL or a retention partition key; they are partitioned by UTC day only. A push is limited to 60 UTC days (was 60 day/retention partitions).
- `lokihouse.example.yaml` now shows every option with its default, and the Debian package installs it as `/etc/lokihouse/lokihouse.yaml`.
- Debian package: built with Go 1.27.3 (0.8.0 still downloaded 1.27.2).

### Documentation

- New retention section (`retention_period`, `retention_stream`); corrected the limits tables (keys that do not exist, wrong defaults); documented `query.pushdown`, the `compactor` keys and that there are no per-tenant overrides (new divergence).

## [0.8.0] - 2026-10-22

### Security

- Built with Go 1.27.3, which fixes GO-2026-6809 (`crypto/x509` intermediate certificate distrust).

### Added

- Container image: `LOKIHOUSE_HTTP_LISTEN_PORT` sets `server.http_listen_port`.
- Container image: `LOKIHOUSE_CLICKHOUSE_PASSWORD` and `LOKIHOUSE_CLICKHOUSE_PASSWORD_FILE` set `clickhouse.password` and `clickhouse.password_file`; the install guide documents how to pass the ClickHouse password to the container.

## [0.7.0] - 2026-10-13

lokihouse is now a release candidate: feature complete, not yet proven in production.

### Added

- With `query.querier.multi_tenant_queries_enabled`, `index/stats`, `index/volume`, `index/volume_range`, `detected_labels` and `patterns` accept several tenants (`a|b`), as in Loki.
- `clickhouse.dial_timeout`, `clickhouse.read_timeout`, `clickhouse.max_open_conns` and `clickhouse.max_idle_conns`. The pool now defaults to 100 connections (was clickhouse-go's 10) and the dial timeout to 5s (was 30s).

### Changed

- Processed delete requests now physically remove the deleted rows from disk (`APPLY DELETED MASK`); before, they stayed on disk, hidden, until a merge or retention dropped their partition.
- `GET /ready` returns 503 when ClickHouse is unreachable (it always returned 200 before).
- A push spanning more than 60 day/retention partitions is rejected with 400 (discard reason `too_many_partitions`) instead of failing in ClickHouse with 500 forever; pushes over 8 partitions bypass the async-insert buffer, so a backfill can no longer fail other pushes that share its flush.
- Line filters (`|=`, and the literals of `|~`) now use the `line_text` full-text index, which no query used before: ClickHouse skips the granules without a match instead of reading every line of the selected streams.

### Fixed

- `delete_requests` is created as `ReplacingMergeTree(version)`. Before, a merge kept the last-inserted status of a delete request instead of the newest, so with skewed clocks between instances a cancelled request could reappear as processed. Existing tables are not changed; `docs/operations.md` shows how to rebuild them.

## [0.6.0] - 2026-10-13

### Added

- Signed apt repository (suites `trixie` and `trixie-snapshot`, amd64 and arm64)
  published with the documentation.
- Container image `ghcr.io/bzed/lokihouse` (linux/amd64 and linux/arm64), signed
  with cosign, with SBOM and provenance.
- `SECURITY.md`, `CONTRIBUTING.md` and this changelog.

### Changed

- Pinned Loki commit bumped from `fbc3f077` to `bc196286` (2026-10-12). The Loki
  code lokihouse copies is unchanged between the two; unit, cluster and oracle
  suites pass.

### Fixed

- Delete requests: a status change (processed, cancelled) written in the same
  clock tick as the previous write could lose to it; versions are now strictly
  increasing.
- Documentation links that pointed at the site root instead of `/lokihouse/`.
- The man page title (lintian `wrong-manual-section`).

## [0.5.0] - 2026-10-11

### Added

- Graceful shutdown, Debian packaging with a hardened systemd unit, user and
  reference documentation, CI, per-tenant limits, multi-tenant queries, metrics
  and query statistics, a Loki benchmark, and memory/goroutine leak checks
  (goleak, pprof, soak test).
