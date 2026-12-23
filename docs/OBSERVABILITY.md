# Atlas observability

Atlas exposes a Prometheus-compatible metrics endpoint from an optional, dedicated
listener. The endpoint is disabled by default and is never mounted on the public
API listener. This document covers the metrics available in the current
single-instance deployment, the access controls, and the parts that are still
outside this foundation.

## Enable the metrics listener

The API and the metrics listener are separate HTTP servers. Enabling metrics does
not add `/metrics` to the public Atlas API, bypass API-key authentication, or
change the existing `/healthz` and `/readyz` contracts.

| Variable | Default | Purpose |
| --- | --- | --- |
| `ATLAS_METRICS_ADDR` | empty (disabled) | Dedicated metrics listen address in `host:port` form. An empty value disables the listener completely. |
| `ATLAS_METRICS_TOKEN` | empty | Optional bearer token. Required when `ATLAS_METRICS_ADDR` is not a loopback address. Must be at least 16 characters. |
| `ATLAS_METRICS_QUEUE_REFRESH_INTERVAL` | `30s` | How often aggregate webhook queue depth is refreshed. Must be between `5s` and `10m`. |

Recommended local-only configuration:

```sh
ATLAS_METRICS_ADDR=127.0.0.1:9090 go run ./cmd/atlas
curl -fsS http://127.0.0.1:9090/metrics
```

A loopback address can be used without a token. For any non-loopback address,
Atlas refuses to start unless `ATLAS_METRICS_TOKEN` is configured. Supply the
token to Prometheus through a protected credentials file or secret manager, not
as a URL query parameter. Prometheus sends it as:

```text
Authorization: Bearer <ATLAS_METRICS_TOKEN>
```

Do not expose the metrics listener directly to the public internet. Terminate
TLS and enforce network policy in front of it, or keep it on a private VPC
interface. If a reverse proxy fronts the listener, restrict the source network
and do not log the `Authorization` header. Atlas does not provide TLS on the
metrics listener; the listener is intended for loopback, a private interface, or
a trusted local proxy.

The Docker Compose stack passes the three metrics variables through to the
`atlas` service. The metrics listener has no published host port by default. For
controlled local diagnostics, use a Compose override that binds a host port to
`127.0.0.1`; do not add a public metrics port to the normal stack.

## Metrics

All metric names use the `atlas_` namespace. Labels are deliberately bounded and
never contain endpoint IDs, delivery IDs, event IDs, webhook URLs, payloads,
request bodies, API keys, database credentials, or record contents.

### HTTP

| Metric | Type | Labels | Meaning |
| --- | --- | --- | --- |
| `atlas_http_requests_total` | counter | `method`, `route`, `status` | Completed API requests. |
| `atlas_http_request_duration_seconds` | histogram | `method`, `route`, `status` | Request duration with API-oriented buckets from 1 ms to 10 s. |
| `atlas_http_requests_in_flight` | gauge | none | Requests currently being served by the API listener. |

Route labels are normalized route patterns such as `/records/{id}`,
`/api-keys/{id}/role`, and `/webhooks/{id}/deliveries`. Unmatched routes use the
literal `unmatched`. Unknown methods use `other`, and non-standard status codes
use `other`. Query strings and raw path values are never recorded.

### PostgreSQL pool

These metrics are read from the local `pgxpool` statistics API at scrape time.
They do not execute SQL and do not expose connection strings or credentials.

| Metric | Type | Labels | Meaning |
| --- | --- | --- | --- |
| `atlas_db_pool_connections` | gauge | `state` (`total`, `acquired`, `idle`, `constructing`, `max`) | Current pool connection counts and configured maximum. |
| `atlas_db_pool_acquires_total` | counter | none | Cumulative successful pool acquires. |
| `atlas_db_pool_empty_acquires_total` | counter | none | Cumulative acquires that waited because the pool was empty. |
| `atlas_db_pool_canceled_acquires_total` | counter | none | Cumulative acquires canceled by a context. |

`atlas_db_pool_connections{state="max"}` reflects the validated
`ATLAS_DB_POOL_MAX_CONNS` value. This PR does not change pool defaults or sizing.

### Webhook delivery and worker

| Metric | Type | Labels | Meaning |
| --- | --- | --- | --- |
| `atlas_webhook_delivery_attempts_total` | counter | `event_type` | HTTP delivery attempts made by the worker. |
| `atlas_webhook_deliveries_succeeded_total` | counter | `event_type` | Deliveries persisted as `succeeded`. |
| `atlas_webhook_deliveries_failed_total` | counter | `event_type` | Deliveries persisted as terminal `failed`. |
| `atlas_webhook_delivery_retries_total` | counter | `event_type` | Delivery outcomes persisted as retryable pending work. |
| `atlas_webhook_worker_running` | gauge | none | `1` while the worker is running, `0` after shutdown begins or completes. |
| `atlas_webhook_worker_in_flight` | gauge | none | Deliveries currently being processed. |
| `atlas_webhook_worker_outstanding` | gauge | none | Claimed deliveries not yet processed. |
| `atlas_webhook_worker_claim_failures_total` | counter | none | Claim attempts that failed to read from storage. |
| `atlas_webhook_queue_deliveries` | gauge | `status` (`pending`, `delivering`) | Aggregate persisted queue depth, refreshed on a timer. |
| `atlas_webhook_queue_refresh_errors_total` | counter | none | Failed aggregate queue refreshes. |

`event_type` is limited to `record.created`, `record.updated`,
`record.deleted`, and `other`.

Success and failure counters are incremented only after the corresponding
persisted store operation succeeds. A successful HTTP response whose completion
update loses its claim is not counted as a successful delivery. Retry counters
count persisted retry outcomes, not every log line from a rejected endpoint.

Queue depth uses one short statement with two status-specific scalar
subqueries:

```sql
SELECT
  (SELECT count(*) FROM atlas_webhook_deliveries WHERE status = 'pending') AS pending,
  (SELECT count(*) FROM atlas_webhook_deliveries WHERE status = 'delivering') AS delivering;
```

Both counts are returned from one statement, so they share the same snapshot and
cannot mix counts from different worker transitions. The query runs on the
bounded refresh interval, uses the existing runtime pool, and keeps the last
successful values when a refresh fails. The default 30-second interval is
intentionally conservative; do not set it below the operational need for queue
visibility.

### Queue-depth query plan

The two status predicates allow PostgreSQL to use the existing partial indexes
from migrations 11 and 16:

- `atlas_webhook_deliveries_due_idx` on `next_attempt_at WHERE status = 'pending'`
- `atlas_webhook_deliveries_claim_expiry_idx` on `claimed_until WHERE status = 'delivering'`

This is a measured comparison, not a production capacity guarantee. It was run
against a disposable PostgreSQL 16.16 instance with 1,512,000 delivery rows:
1,000,000 `succeeded`, 500,000 `failed`, 10,000 `pending`, and 2,000
`delivering`. The table was 207 MB and its indexes were 275 MB; `VACUUM
(ANALYZE)` had run before the samples.

| Query | Measured plan | Execution time (three samples) | Representative shared buffers |
| --- | --- | --- | --- |
| Original unfiltered `count(*) FILTER` | Parallel Seq Scan over all 1.5M rows | 121.049 ms, 121.467 ms, 117.659 ms | `hit=9600 read=16920` (worker totals) |
| Status-specific scalar subqueries | Index Only Scan on `due_idx`; Index Only Scan on `claim_expiry_idx` | 1.250 ms, 1.203 ms, 1.163 ms | `hit=14`, heap fetches 0 |

The original query scanned the retained terminal rows even though only the small
active queue was needed. The status-specific query visited 10,000 pending and
2,000 delivering index entries. The planner's estimated cost was 40,120.22 for
the original aggregate and 265.62 for the scalar-subquery form; those are planner
estimates, while the execution times above are measured samples. A `WHERE status
IN (...)` variant was also measured but still used a parallel sequential scan
and was rejected. `UNION ALL` produced the same two index-only scans but returns
two rows instead of one; the scalar-subquery form is simpler for the store API.

The planner can choose a sequential scan if statistics or the visibility map
make an index-only scan unattractive, and recently changed active rows can cause
bounded heap fetches. Those fetches are limited to the partial indexes' active
rows, not the retained history. No additional index or migration is required for
this query. Do not add a full-table status index solely to optimize this
collector; existing partial indexes already cover the two statuses and avoid
increasing write amplification for the high-volume terminal history.

Migration and rollback: none. This optimization changes only the query text; the
schema remains at migration version 17. Reverting the application code restores
the previous query without a database rollback.

### Maintenance command

`atlas webhook-retention` is a separate short-lived process, so its metrics are
not registered in the API process registry. It emits structured completion logs
instead:

```json
{"msg":"webhook_retention_completed","execution_count":1,"outcome":"success","limit_reached":false,"succeeded_deleted":12,"failed_deleted":3,"total_deleted":15,"batches":1,"duration_ms":18}
```

When the configured batch limit is reached it also emits
`webhook_retention_batch_limit_reached` with `execution_count`, `outcome`,
`limit_reached`, `max_batches`, and `batch_size`. Configuration, schema,
privilege, and execution failures retain the existing non-zero exit behavior and
structured error messages from `cmd/atlas`; their events include
`execution_count=1` and `outcome=failed`. Collect these logs with the platform
log service and derive execution counts, outcomes, deleted counts, batch counts,
and duration externally. Do not expect a Pushgateway or an API `/metrics` series
for this command.

## Health and readiness

- `/healthz` remains a lightweight liveness handler.
- `/readyz` remains the readiness handler and performs the existing bounded
  PostgreSQL ping. Database unavailability therefore makes readiness fail.
- A metrics listener bind failure during explicit startup configuration prevents
  startup with a clear configuration error. A later metrics-server error is
  logged and does not change API readiness or liveness.
- Metrics collection never adds a database query to `/healthz` or `/readyz`.

## Prometheus scrape example

This is documentation only; it does not provision Prometheus or Grafana.

```yaml
scrape_configs:
  - job_name: atlas
    metrics_path: /metrics
    scrape_interval: 30s
    authorization:
      credentials_file: /etc/prometheus/atlas-metrics-token
    static_configs:
      - targets: ["atlas.internal.example:9090"]
```

For a loopback-only local listener, omit `authorization` and scrape
`127.0.0.1:9090`. A 15–30 second scrape interval is a reasonable starting point;
the queue gauge itself refreshes only every 30 seconds by default.

## Useful alert conditions

These are starting points, not a complete incident policy:

- sustained HTTP 5xx ratio or `atlas_http_request_duration_seconds` p95 above the
  service objective;
- `atlas_http_requests_in_flight` at the configured concurrency limit;
- `atlas_db_pool_connections{state="acquired"}` at
  `atlas_db_pool_connections{state="max"}`, or a rising
  `atlas_db_pool_empty_acquires_total`;
- a rising terminal-failure rate, a growing `pending` queue, or
  `atlas_webhook_worker_running == 0` while the API is supposed to serve;
- `atlas_webhook_worker_claim_failures_total` increasing;
- missing `webhook_retention_completed` log events for longer than the expected
  schedule.

## Current limitations

- Metrics are process-local. With more than one Atlas instance, each target must
  be scraped separately; there is no cross-instance aggregation in Atlas.
- There is no authentication integration with the API-key system and no
  per-tenant metric label. The dedicated listener and bearer token are the
  metrics access boundary.
- Go runtime, process, HTTP client, SQL statement, and per-endpoint webhook
  metrics are not included in this foundation.
- Queue depth is aggregate only. It is refreshed by polling, not exposed from a
  transactional queue event stream.
- The maintenance command is observed through external log collection, not
  through the API metrics endpoint or a Pushgateway.
- Atlas has not been validated against a live DigitalOcean App Platform or
  Managed PostgreSQL deployment by this change. Network placement, TLS to
  PostgreSQL, secret wiring, and private VPC reachability for scraping must be
  validated in the target environment.
- The intended initial topology is one Atlas application instance. Horizontal
  scaling, distributed rate limiting, and cross-instance queue accounting remain
  out of scope.
