# Atlas MVP deployment guide

This guide runs Atlas and PostgreSQL as a four-service core Docker Compose stack, including one-shot provisioning and migration services, with an opt-in maintenance-profile service for webhook retention. It is intended for local development and a single-host controlled staging deployment, not for multi-region or high-availability production.

For the DigitalOcean App Platform staging contract, including VPC networking, Managed PostgreSQL TLS, DOCR digest deployments, and role-separated jobs, see [DIGITALOCEAN_STAGING.md](DIGITALOCEAN_STAGING.md).

## Architecture

- `postgres` runs the pinned PostgreSQL 16 Alpine image with a named volume at `/var/lib/postgresql/data`.
- `provision` is a one-shot service that creates the bootstrap, migration, runtime, and webhook-maintenance roles, removes broad database/schema grants, and performs the ownership transfer on an existing database. It never resets existing role passwords.
- `migrate` is a one-shot service that connects with the migration role, runs `atlas migrate`, reconciles the explicit runtime and maintenance ACL matrices, and exits.
- `atlas` is built from the repository `Dockerfile`, runs as UID/GID `65532`, connects with the runtime role, and starts only after the `migrate` service exits successfully.
- `webhook-retention` is an opt-in maintenance-profile job that uses only the dedicated maintenance role. It is not started by a normal `docker compose up`.
- Atlas verifies the schema on startup and fails clearly if the database is older, newer, incomplete, or uninitialized. It does not execute migrations during application startup.
- PostgreSQL is not published to the host. Atlas is the only exposed service, and its host binding defaults to `127.0.0.1`.
- Atlas health checks call its own `/readyz` endpoint through the `atlas healthcheck` command. `/healthz` remains a lightweight liveness probe.
- An optional, separately bound Prometheus metrics listener is disabled by default; `/metrics` is never added to the public API listener. See [OBSERVABILITY.md](OBSERVABILITY.md) for access requirements.
- Atlas serves the built React admin dashboard from `/admin/`; the image embeds the assets and requires no extra frontend service.
- Compose rotates container logs with bounded `json-file` settings.

## Prerequisites

- Docker Engine with the Compose v2 plugin.
- `curl` for probe verification.
- `jq` for the examples that read JSON.
- `openssl` to generate four database passwords.

## CI image publishing

The `Publish Atlas Image` workflow (`.github/workflows/publish-image.yml`) runs
only after the `Go CI` workflow succeeds for a push to `main`. It checks out the
exact validated commit, builds the repository `Dockerfile` once, pushes the image
to DOCR tagged with the full Git commit SHA, and records the immutable SHA-256
digest. It does not deploy, and it cannot run for pull requests, forks, or
feature branches.

Required repository configuration:

| Name | Kind | Purpose |
| --- | --- | --- |
| `DIGITALOCEAN_ACCESS_TOKEN` | Actions secret | Authenticates the short-lived DOCR registry login. |
| `DOCR_REGISTRY_NAME` | Actions variable | DigitalOcean registry name. |
| `DOCR_REPOSITORY` | Actions variable | Repository inside the registry. |

The job summary and the `atlas-image-digest-<run-id>-<run-attempt>` artifact
contain the Git commit, registry, repository, tag, digest, and immutable image
reference. Use that digest in the reviewed staging spec; production promotion
must reuse the same digest and requires separate explicit approval. See
[DIGITALOCEAN_STAGING.md](DIGITALOCEAN_STAGING.md#docr-image-publishing-and-digest-promotion)
for the full promotion and rollback procedure.

## Configure the stack

From the repository root:

```sh
cp .env.example .env
chmod 600 .env
openssl rand -base64 32
```

Generate four independent values and put them in `POSTGRES_PASSWORD`, `ATLAS_MIGRATION_PASSWORD`, `ATLAS_RUNTIME_PASSWORD`, and `ATLAS_MAINTENANCE_PASSWORD` in `.env`. Do not commit `.env`; it is ignored by Git and excluded from the Docker build context. Compose treats `$` specially in `.env` values; the generated base64 value avoids it. If you choose another password, escape `$` as `$$` or use Compose's quoting rules.

Important variables:

| Variable | Required | Default | Purpose |
| --- | --- | --- | --- |
| `POSTGRES_PASSWORD` | Yes | none | Bootstrap PostgreSQL password. It is used only by the one-shot provision service as `PGPASSWORD`; it is not passed to the runtime or migration service. |
| `POSTGRES_DB` | No | `atlas` | Database created by PostgreSQL and used by Atlas. |
| `POSTGRES_USER` | No | `atlas` | Bootstrap PostgreSQL role. Existing volumes must keep their original user. |
| `ATLAS_BOOTSTRAP_ROLE` | No | `POSTGRES_USER` value (`atlas`) | Bootstrap role used by `atlas provision`. |
| `ATLAS_MIGRATION_ROLE` | No | `atlas_migrator` | Migration role used by `atlas migrate`. |
| `ATLAS_RUNTIME_ROLE` | No | `atlas_runtime` | Runtime role used by the Atlas server and `provision-key`. |
| `ATLAS_MAINTENANCE_ROLE` | No | `atlas_maintenance` | Dedicated role used only by `atlas webhook-retention`. |
| `ATLAS_MIGRATION_PASSWORD` | Yes | none | Password used when creating the migration role. An existing role keeps its current password. |
| `ATLAS_RUNTIME_PASSWORD` | Yes | none | Password used when creating the runtime role. An existing role keeps its current password. |
| `ATLAS_MAINTENANCE_PASSWORD` | Yes | none | Password used when creating the maintenance role. An existing role keeps its current password. |
| `ATLAS_PROVISION_MODE` | No | `upgrade` | `upgrade` is idempotent and supports restarts. `fresh` refuses to run when application tables already exist. |
| `ATLAS_DATABASE_SSL_MODE` | No | `disable` in Compose | PostgreSQL TLS policy. Local Compose explicitly uses `disable`; production must use `verify-full`. When the application setting is unset outside Compose, it defaults to `verify-full`. |
| `ATLAS_DATABASE_CA_CERT` | With `verify-full` | none | PEM contents of the trusted PostgreSQL CA certificate. Supply through the deployment secret manager or encrypted environment configuration; do not provide a file path. |
| `ATLAS_DB_POOL_MAX_CONNS` | No | `5` | Maximum PostgreSQL connections held by one Atlas process. This is a per-process limit, not a database-wide limit. |
| `ATLAS_DB_POOL_MIN_CONNS` | No | `0` | Minimum connections maintained by each process. Keep at `0` unless measurements justify idle connections. |
| `ATLAS_DB_POOL_MAX_CONN_LIFETIME` | No | `30m` | Maximum age of a pooled connection before it is replaced. |
| `ATLAS_DB_POOL_MAX_CONN_IDLE_TIME` | No | `5m` | Maximum time an idle connection may remain in the pool. It must not exceed the maximum lifetime. |
| `ATLAS_DB_POOL_HEALTH_CHECK_PERIOD` | No | `30s` | Interval for pool health and minimum-connection checks. |
| `ATLAS_DB_CONNECT_TIMEOUT` | No | `5s` | Bound for connection establishment and pool liveness pings. |
| `COMPOSE_PROJECT_NAME` | No | `atlas` | Compose project and volume prefix. |
| `ATLAS_BIND_ADDRESS` | No | `127.0.0.1` | Host address for the Atlas port. Keep localhost unless a firewall or trusted reverse proxy fronts the service. |
| `ATLAS_PORT` | No | `8080` | Published host port for Atlas. |
| `ATLAS_IMAGE` | No | `atlas:local` | Image tag Compose runs. A staging deployment can point this at a reviewed registry image. |
| `ATLAS_MIGRATION_TIMEOUT` | No | `10m` | Overall limit for the one-shot migration command. |
| `ATLAS_MIGRATION_LOCK_TIMEOUT` | No | `30s` | Database lock wait limit for migration acquisition. |
| `ATLAS_MIGRATION_STATEMENT_TIMEOUT` | No | `10m` | Per-statement limit for migration SQL. |
| `ATLAS_HEALTHCHECK_URL` | No | `http://127.0.0.1:8080/readyz` | URL used by the container health check. Change it only if the internal Atlas port changes. |
| `ATLAS_ADMIN_DIR` | No | `web/dist` | Directory containing the built admin dashboard assets. The image and a source checkout use the default. |
| `ATLAS_REQUIRE_HTTPS` | No | `false` | When `true`, redirect safe requests to HTTPS and reject insecure state-changing requests. |
| `ATLAS_PUBLIC_URL` | When HTTPS is required | none | Public HTTPS origin used for redirects; it must not contain credentials, a path, a query, or a fragment. |
| `ATLAS_TRUSTED_PROXY_CIDRS` | No | none | Comma-separated CIDRs of immediate reverse proxies whose `X-Forwarded-For` and `X-Forwarded-Proto` headers are trusted. When empty, Atlas ignores all forwarding headers and uses the direct peer. `0.0.0.0/0`, `::/0`, and their normalized mapped equivalents are rejected. |
| `ATLAS_MAX_CONCURRENT_REQUESTS` | No | `256` | Bounded in-flight request limit. |
| `ATLAS_RATE_LIMIT_PER_KEY` | No | `120` | Per-key fixed-window limit; `0` disables it. |
| `ATLAS_RATE_LIMIT_PER_IP` | No | `600` | Per-resolved-client fixed-window limit; `0` disables it. |
| `ATLAS_RATE_LIMIT_WINDOW` | No | `1m` | Fixed-window duration. |
| `ATLAS_RATE_LIMIT_MAX_CLIENTS` | No | `10000` | Bounded identity-table capacity. |
| `ATLAS_WEBHOOK_POLL_INTERVAL` | No | `1s` | Webhook worker polling interval; 100ms–1m. |
| `ATLAS_WEBHOOK_SHUTDOWN_TIMEOUT` | No | `10s` | Grace period for in-flight delivery requests during shutdown; 1s–5m. |
| `ATLAS_WEBHOOK_LEASE_DURATION` | No | `5m` | Claim ownership window before recovery; 30s–1h and not shorter than the shutdown timeout. |
| `ATLAS_WEBHOOK_RETENTION_BATCH_SIZE` | No | `500` | Rows deleted per maintenance transaction; hard maximum 500. |
| `ATLAS_WEBHOOK_RETENTION_MAX_BATCHES` | No | `100` | Per-run database-load bound for webhook retention; maximum 1000. |
| `ATLAS_WEBHOOK_RETENTION_TIMEOUT` | No | `5m` | Whole-command timeout for webhook retention; 1s–1h. |
| `ATLAS_METRICS_ADDR` | No | empty (disabled) | Optional dedicated Prometheus metrics listen address. Leave empty to disable. A non-loopback address requires `ATLAS_METRICS_TOKEN`. |
| `ATLAS_METRICS_TOKEN` | With non-loopback metrics | none | Bearer token for the metrics listener, at least 16 characters. Store it in the deployment secret manager. |
| `ATLAS_METRICS_QUEUE_REFRESH_INTERVAL` | No | `30s` | Aggregate webhook queue metric refresh interval; 5s–10m. |

Compose constructs four non-secret connection strings and supplies each password separately as `PGPASSWORD`:

```text
provision:  postgres://<POSTGRES_USER>@postgres:5432/<POSTGRES_DB>?sslmode=disable
migration:  postgres://<ATLAS_MIGRATION_ROLE>@postgres:5432/<POSTGRES_DB>?sslmode=disable
runtime:    postgres://<ATLAS_RUNTIME_ROLE>@postgres:5432/<POSTGRES_DB>?sslmode=disable
maintenance: postgres://<ATLAS_MAINTENANCE_ROLE>@postgres:5432/<POSTGRES_DB>?sslmode=disable
```

The runtime and migration containers never receive the bootstrap password. The runtime service never receives maintenance credentials. `atlas migrate` never falls back to `DATABASE_URL`. Atlas does not log the connection URL, password, request headers, or request bodies. Keep role and database names to simple URL-safe identifiers; otherwise URL-encode them in the connection string. PostgreSQL runs only on the private Compose network, so `ATLAS_DATABASE_SSL_MODE=disable` is an explicit local-development exception for this single-host MVP topology, not a production default. Do not expose PostgreSQL directly; use `docker compose exec` for operator access. See [DATABASE_ROLES.md](DATABASE_ROLES.md) for the role model and the exact ownership-transfer procedure.

## PostgreSQL TLS

Production Atlas connections use PostgreSQL TLS with certificate-chain and hostname verification. Set `ATLAS_DATABASE_SSL_MODE=verify-full` and provide the trusted CA certificate PEM in `ATLAS_DATABASE_CA_CERT`. Atlas loads that value as PEM data, verifies the server certificate chain, and verifies the hostname from the connection URL. Any verification failure stops the connection; Atlas does not retry with `sslmode=require`, `sslmode=prefer`, or `sslmode=disable`.

For DigitalOcean Managed PostgreSQL:

1. Obtain the cluster CA certificate from the DigitalOcean control panel or API. Do not use a certificate from an unrelated cluster.
2. Store the complete PEM contents in the App Platform encrypted environment variable `ATLAS_DATABASE_CA_CERT` for every Atlas component that connects to PostgreSQL: runtime, migration, provisioning, and maintenance.
3. Set `ATLAS_DATABASE_SSL_MODE=verify-full` in the runtime, migration, provisioning, and maintenance components. The application default is already `verify-full`; make it explicit in deployment configuration so a missing value cannot be mistaken for a local-development setting.
4. Use the managed database hostname in `DATABASE_URL`, `ATLAS_MIGRATION_DATABASE_URL`, and `ATLAS_MAINTENANCE_DATABASE_URL`, and use `sslmode=verify-full` in those URLs for clarity. The environment policy is authoritative and overrides any weaker URL `sslmode`.
5. Keep the bootstrap, migration, runtime, and maintenance URLs and credentials separate. TLS does not replace the separate-role controls.

`verify-full` is different from merely enabling encryption. `sslmode=require` encrypts traffic but does not authenticate the server certificate or hostname, so it does not protect against a wrong or impersonated database endpoint. `verify-full` checks both the certificate chain against the configured CA and the server hostname against the certificate. Certificate and hostname verification must remain enabled for production because an encrypted connection to an unverified endpoint can still expose credentials and data to an attacker.

`ATLAS_DATABASE_CA_CERT` is PEM content, not a path. Never commit the certificate, a populated environment file, or a database URL. Missing, unreadable, malformed, or non-CA PEM data fails before a connection is attempted. The same TLS configuration is used by runtime and migration connections, and by `atlas provision`, `atlas db-check`, `atlas provision-key`, and `atlas webhook-retention`.

Local Compose sets `ATLAS_DATABASE_SSL_MODE=disable` explicitly because PostgreSQL is reachable only on the private Compose network and is not published to the host. Do not copy that setting to a shared or production deployment. This repository has not been tested against an actual DigitalOcean Managed PostgreSQL instance; validate the CA value, hostname, VPC connectivity, and App Platform secret wiring against the real cluster before production rollout.

## PostgreSQL connection pool

Atlas applies the same explicit pool policy to the runtime server, `atlas migrate`, `atlas provision`, `atlas db-check`, `atlas provision-key`, and `atlas webhook-retention`. The environment values override `pool_*` parameters in a connection URL, so a URL cannot silently raise the limit or remove the lifecycle bounds. The policy is applied after the TLS policy; pool tuning does not disable `verify-full`.

The initial deployment target is one Atlas application instance. One instance keeps the MVP connection budget and deployment overlap predictable; scaling is a separate capacity decision. Size against the managed database connection limit, not CPU count:

```text
maximum application connections = ATLAS_DB_POOL_MAX_CONNS × number of Atlas instances
```

With the default `ATLAS_DB_POOL_MAX_CONNS=5` and one instance, the runtime budget is 5. Reserve capacity outside that budget for:

- the one-shot migration process, which may overlap a rolling deployment;
- the one-shot provisioning process;
- `db-check` and operator access;
- monitoring, backup, and other database clients;
- headroom for reconnects and operational work.

With the defaults, one runtime instance plus migration, provisioning, `db-check`, and maintenance processes at 5 connections each can reach 25 concurrent connections before administration, monitoring, and headroom. Treat 30 connections as a practical planning floor if those workloads can overlap. This is a budget example, not a performance claim: verify the actual limit for the selected DigitalOcean plan and keep the runtime, migration, provisioning, maintenance, and administrative budgets inside it. If the plan has fewer connections, lower `ATLAS_DB_POOL_MAX_CONNS` and keep the one-shot processes sequential.

The defaults are deliberately conservative: `MIN_CONNS=0` avoids reserving idle connections, the maximum is bounded, connection lifetime and idle time are finite, health checks are periodic, and connection establishment has a five-second timeout. Increasing the pool size is not assumed to improve performance. Measure before changing it.

When App Platform instance counts increase, recalculate the budget before scaling. For example, three instances with a per-instance maximum of 5 consume up to 15 runtime connections before migration, provisioning, administration, and monitoring. Reduce the per-instance maximum or select a plan with enough total connections. The pool policy remains bounded because each process applies the same settings; it does not create an application-level retry loop.

Use `ATLAS_DB_POOL_MIN_CONNS` only when there is a demonstrated need to keep connections warm. A nonzero minimum reserves database capacity even when the process is idle and reduces the capacity available to migration and administration. `ATLAS_DB_POOL_MAX_CONN_LIFETIME` must be greater than or equal to `ATLAS_DB_POOL_MAX_CONN_IDLE_TIME`, and `ATLAS_DB_POOL_HEALTH_CHECK_PERIOD` must not exceed the idle time. These durations must be positive and within the documented bounds. Invalid values stop the command before a database connection is opened.

Validation bounds are: maximum connections `1`–`50`; minimum connections `0`–maximum; maximum lifetime `1m`–`24h`; maximum idle time `1m`–`12h`; health-check period `1s`–`5m` and no longer than the idle time; connection timeout `1s`–`30s`. A URL `pool_*` parameter is overwritten by these settings, so it cannot bypass the budget.

The complete budget is:

```text
database connection limit >= (ATLAS_DB_POOL_MAX_CONNS × Atlas instances)
                            + migration reserve
                            + provisioning reserve
                            + db-check/admin/monitoring reserve
                            + headroom
```

This repository has not been benchmarked against a production DigitalOcean deployment. The defaults are a safe initial budget, not a claim of production performance.

## Start the complete application

```sh
docker compose up -d --build
docker compose ps
docker compose logs -f atlas
```

Expected state: `postgres` is `healthy`, `provision` runs once and exits `0`, `migrate` runs once and exits `0`, then `atlas` starts and becomes `healthy`. Atlas will not start before PostgreSQL passes its health check and both one-shot services complete successfully. Inspect provisioning and migration output with:

```sh
docker compose logs --no-color provision migrate
```

The log line `provision_completed` reports `mode`; `migration_completed` includes `from_version`, `to_version`, `applied_versions`, and `duration_ms`. Neither line includes credentials.

Verify the public probes:

```sh
curl -fsS http://127.0.0.1:8080/healthz
curl -fsS http://127.0.0.1:8080/readyz
```

`/healthz` returns an empty `200`. `/readyz` returns `{"status":"ready"}` when PostgreSQL is reachable. If `/healthz` succeeds but `/readyz` returns `503`, the Atlas process is alive but its database ping failed.

## Application metrics

Metrics are disabled unless `ATLAS_METRICS_ADDR` is set. When enabled, Atlas starts a separate metrics HTTP listener; the public API listener does not route `/metrics`. For loopback-only local inspection:

```sh
ATLAS_METRICS_ADDR=127.0.0.1:9090 go run ./cmd/atlas
curl -fsS http://127.0.0.1:9090/metrics
```

A non-loopback address is rejected unless `ATLAS_METRICS_TOKEN` is at least 16 characters. Prometheus must send it as a bearer token. Put the token in a protected credentials file or secret manager, not in the URL. Use private VPC networking or a firewall/reverse proxy; Atlas does not provide TLS on the metrics listener.

Compose passes `ATLAS_METRICS_ADDR`, `ATLAS_METRICS_TOKEN`, and `ATLAS_METRICS_QUEUE_REFRESH_INTERVAL` to the `atlas` service but does not publish a metrics port by default. For controlled local diagnostics, bind a host port to `127.0.0.1` with a Compose override; do not add a public metrics port. The aggregate webhook queue gauge refreshes every 30 seconds by default and keeps its last successful values when a refresh fails.

The API process exposes HTTP request, pool, webhook delivery, worker, and queue metrics. The one-shot `webhook-retention` command emits `webhook_retention_completed` and, when applicable, `webhook_retention_batch_limit_reached` structured logs; collect these through the platform log service. There is no Pushgateway or API metric series for the maintenance process. See [OBSERVABILITY.md](OBSERVABILITY.md) for metric names, labels, security, Prometheus configuration, alert examples, and limitations.

## Admin dashboard

The image embeds the built React dashboard and Atlas serves it at `/admin/`; no additional frontend service or port is required:

```sh
curl -fsS http://127.0.0.1:8080/admin/ >/dev/null
```

Sign in with an administrator API key. Credentials stay in memory by default; the optional "Remember for this tab only" setting uses per-tab `sessionStorage`, never `localStorage`. API-key and webhook secrets are shown once in a temporary dialog and are not written to query caches or browser storage. Use a dedicated, expiring administrator key and do not share a browser profile for operator access.

The dashboard is a static SPA with a restrictive Content Security Policy. Atlas still authenticates every API request; the SPA does not create a server-side session or cookie. When deploying behind HTTPS, set `ATLAS_REQUIRE_HTTPS=true` and `ATLAS_PUBLIC_URL` to the public origin. Safe GET and HEAD requests are redirected; insecure state-changing requests are rejected.

Atlas uses one trusted-proxy policy for client identity, HTTPS enforcement, HSTS, and rate limiting. When `ATLAS_TRUSTED_PROXY_CIDRS` is empty, Atlas uses only the immediate socket peer and ignores `X-Forwarded-For`, `X-Forwarded-Proto`, `Forwarded`, and `X-Real-IP`. This is direct-peer-only behavior and is the safe default.

When the immediate peer is inside a configured trusted CIDR, Atlas processes `X-Forwarded-For` from right to left. It skips trusted proxy hops and uses the first valid untrusted address as the client. A malformed entry encountered before that address causes a safe fallback to the immediate peer. A malformed entry to the left of an already-resolved client is ignored. If no usable client address is found, Atlas uses the immediate peer. `Forwarded` and `X-Real-IP` are never used for identity.

`X-Forwarded-Proto` is trusted only from a configured immediate peer and only when it contains exactly one header field with exactly one `http` or `https` value. Surrounding whitespace is trimmed and the value is compared case-insensitively. Comma-separated values, multiple header fields, internal whitespace, invalid tokens, and missing values are all treated as insecure. Ambiguous values never satisfy HTTPS enforcement and never produce HSTS.

The reverse proxy must be the only network path to Atlas, and the Atlas port must not be reachable directly by clients. The proxy must overwrite
`X-Forwarded-For` and `X-Forwarded-Proto` and strip `Forwarded` and `X-Real-IP`. For example, an nginx location can use:

```nginx
proxy_set_header X-Forwarded-Proto $scheme;
proxy_set_header X-Forwarded-For $remote_addr;
proxy_set_header Forwarded "";
proxy_set_header X-Real-IP "";
proxy_set_header X-Forwarded-Host $host;
proxy_set_header X-Forwarded-Port $server_port;
```

Do not use `$proxy_add_x_forwarded_for` when the client can supply `X-Forwarded-For`. Do not configure `0.0.0.0/0`, `::/0`, or their normalized mapped equivalents; Atlas rejects those as universal trust. Broad private ranges such as `10.0.0.0/8` are also unsafe when unrelated workloads, operators, or tenants share that network: any host in the range could supply forwarding headers. Configure only the exact immediate proxy networks.

Malformed direct addresses and requests with no usable client identity share one documented `unknown` rate-limit bucket. This is bounded and fail-closed, but it can cause unrelated invalid requests to share a budget. Invalid client identities are not logged or persisted.

### Verify DigitalOcean App Platform before production

Do not assume DigitalOcean proxy IP ranges or header behavior. Before configuring `ATLAS_TRUSTED_PROXY_CIDRS`, verify in controlled staging:

- What exact source CIDRs App Platform uses to reach the Atlas container, including IPv4 and IPv6.
- Whether those addresses are stable and can be narrowed to the immediate ingress proxies.
- Whether App Platform overwrites client-supplied `X-Forwarded-For` and `X-Forwarded-Proto` values or passes them through.
- Whether there are multiple proxy hops and whether all of them are in the configured trust range.
- Whether the Atlas service can be reached through any path that bypasses the trusted ingress.
- Whether `X-Forwarded-Proto` is exactly `https` for public HTTPS requests.

Use a controlled staging canary or temporary diagnostic to observe `RemoteAddr` and forwarding headers. Do not add production logs containing client identities. If the exact proxy ranges are unavailable, leave `ATLAS_TRUSTED_PROXY_CIDRS` empty: client-IP rate limiting falls back to the ingress address, and HTTPS enforcement behind a TLS-terminating platform proxy may not work until the proxy contract is verified. Never substitute broad platform or VPC ranges as a shortcut. This repository has not validated DigitalOcean proxy behavior against a real staging deployment.

To serve a build from outside the image, mount the assets read-only and set `ATLAS_ADMIN_DIR` to that path. The container root filesystem remains read-only; no runtime writes are required.

## Provision the initial administrator key

Run the one-shot key command inside the running Atlas container and redirect its output directly to a protected file:

```sh
umask 077
docker compose exec -T atlas /atlas provision-key \
  --name initial-admin --role admin > /tmp/atlas-admin.json
jq -r '.api_key' /tmp/atlas-admin.json
```

Store the key in your approved secret manager, then remove the temporary file:

```sh
rm -f /tmp/atlas-admin.json
```

The plaintext API key is returned only once. Do not paste it into shell history, logs, tickets, or source control. For a staging deployment, run the same command from a controlled operator host and capture stdout directly into the secret manager.

`provision-key` only verifies schema compatibility; it does not run migrations. If it reports a schema incompatibility, run the matching `atlas migrate` image first or deploy the application image that matches the database.

## Run basic API operations

Set the key from your secret manager in the current shell, then create and retrieve a record:

```sh
export ATLAS_API_KEY='<from-secret-manager>'
umask 077

curl -fsS -X POST http://127.0.0.1:8080/records \
  -H "Authorization: Bearer ${ATLAS_API_KEY}" \
  -H 'Content-Type: application/json' \
  -d '{"name":"Ada Lovelace","email":"ada@example.test"}' \
  > /tmp/atlas-record.json

jq '{id,name,email}' /tmp/atlas-record.json
RECORD_ID=$(jq -r '.id' /tmp/atlas-record.json)
curl -fsS -H "Authorization: Bearer ${ATLAS_API_KEY}" \
  "http://127.0.0.1:8080/records/${RECORD_ID}" | jq '{id,name,email}'

rm -f /tmp/atlas-record.json
unset ATLAS_API_KEY
```

The same key can be used with `POST /records/bulk`. Both creation endpoints accept an optional `Idempotency-Key` header; see [API.md](API.md) for replay, conflict, and retention behavior.

## Fresh installation and upgrades

For a fresh database, `docker compose up -d --build` creates the database, runs the one-shot provision and migration services, and starts Atlas only after migration succeeds. Verify the `provision_completed` and `migration_completed` logs and the probes before provisioning the first administrator key.

For an existing database upgrade:

1. Take and verify a backup.
2. Test the new image, provisioning, and migration against staging or a restored copy.
3. Stop Atlas without removing PostgreSQL.
4. Run provisioning in upgrade mode:

```sh
ATLAS_PROVISION_MODE=upgrade docker compose run --rm provision
```

5. Run the migration service explicitly:

```sh
docker compose run --rm migrate
```

6. Start Atlas and verify `/readyz` and a known record. Run `docker compose exec -T atlas /atlas db-check` to verify effective runtime privileges.

The provision service is idempotent in upgrade mode and preserves existing role passwords. It transfers application table and sequence ownership to the migration role; the database and `public` schema remain owned by the bootstrap role. Provisioning revokes database `TEMPORARY` and `CREATE` from `PUBLIC` and revokes only schema `CREATE` from `PUBLIC`, preserving `PUBLIC` schema `USAGE` for unrelated roles. Revoking database `TEMPORARY` affects every user of the same database, so shared-database deployments require an explicit impact assessment before provisioning.

> **Shared-database ACL warning:** Before provisioning an existing database, review existing `PUBLIC` grants on Atlas application tables and sequences, the `public` schema, and the database. `atlas migrate` reconciles the runtime ACL matrix and revokes `PUBLIC` privileges on Atlas application tables and sequences. External applications, reporting tools, or database roles that rely on those grants lose access unless the required privileges are moved to explicit grants before migration.

Atlas is forward-only. If the database schema is newer than the application binary, startup fails safely instead of running with an unknown schema. Roll back the application image only when it supports the current schema; otherwise restore a compatible database. A database restore must be followed by `atlas migrate` and a probe check before routing traffic.

## Webhook delivery retention

The approved policy deletes successful deliveries after 90 days and finally failed deliveries after 180 days. Pending and delivering rows are never deleted, including delivering rows whose claim lease has expired. Audit events and webhook endpoints are untouched. See [WEBHOOK_RETENTION.md](WEBHOOK_RETENTION.md) for the full runbook.

The command is explicit and idempotent:

```sh
docker compose --profile maintenance run --rm webhook-retention
```

The maintenance service waits for the one-shot migration service, uses `ATLAS_MAINTENANCE_DATABASE_URL`, and receives only `ATLAS_MAINTENANCE_PASSWORD` as `PGPASSWORD`. It is never part of the normal runtime service environment. Run it once manually after an upgrade, inspect `webhook_retention_completed`, and verify that `pending` and `delivering` rows remain.

For the approved DigitalOcean App Platform architecture, configure a `SCHEDULED` job using the reviewed Atlas image, `run_command: /atlas webhook-retention`, and the cron schedule `0 3 * * *` in UTC. Supply the maintenance URL and PostgreSQL CA through App Platform encrypted environment variables; do not give the maintenance credentials to the runtime component. Do not create or modify DigitalOcean resources as part of this repository change. The app-spec shape is documented in [WEBHOOK_RETENTION.md](WEBHOOK_RETENTION.md#digitalocean-app-platform-schedule).

## Stop and restart safely

Stop Atlas while keeping PostgreSQL and its data:

```sh
docker compose stop atlas
docker compose start atlas
```

Restart the stack without deleting data:

```sh
docker compose restart
```

The `provision` and `migrate` services are one-shot; restarting them reruns the idempotent provisioning and migration checks. If you change the application image, run `docker compose run --rm provision`, then `docker compose run --rm migrate`, before starting the new Atlas container.

Stop and remove containers while preserving the named PostgreSQL volume:

```sh
docker compose down
```

Delete containers and the PostgreSQL volume:

```sh
docker compose down --volumes
```

The last command is destructive. It permanently deletes the local database. Take and verify a backup first.

Atlas handles `SIGTERM` by draining active HTTP requests for up to 10 seconds and gives in-flight webhook deliveries up to 10 seconds to finish. Compose allows 30 seconds before forcing the container down; PostgreSQL gets 30 seconds for a clean shutdown.

## Preserve and restore PostgreSQL data

The named volume is normally `atlas_postgres-data` when `COMPOSE_PROJECT_NAME=atlas`. Confirm it with:

```sh
docker volume ls
docker volume inspect atlas_postgres-data
```

Create a custom-format logical backup without ownership or ACL entries:

```sh
umask 077
docker compose exec -T postgres sh -c \
  'pg_dump -U "$POSTGRES_USER" -d "$POSTGRES_DB" --format=custom --no-owner --no-acl' \
  > "/tmp/atlas-$(date +%Y%m%d-%H%M%S).backup"
```

Keep backups in encrypted, access-controlled storage. Verify restoration into a separate empty database before relying on the backup:

```sh
docker compose exec -T postgres sh -c \
  'createdb -U "$POSTGRES_USER" atlas_restore'

docker compose exec -T postgres sh -c \
  'pg_restore -U "$POSTGRES_USER" -d atlas_restore --no-owner --no-acl' \
  < /tmp/atlas-YYYYMMDD-HHMMSS.backup
```

Do not restore over the live database while Atlas is running. For disaster recovery, stop Atlas, restore into a fresh database or fresh volume, point `POSTGRES_DB` at the restored database if needed, run `docker compose run --rm provision` with `ATLAS_PROVISION_MODE=upgrade`, then `docker compose run --rm migrate`, start Atlas, and verify `/readyz` and a known record. The restore uses `--no-owner` and `--no-acl`, so provisioning must reapply ownership and the explicit ACL matrix. If the restored schema is newer than the application image, startup fails safely; deploy the matching image rather than forcing it. Restore testing does not replace a documented recovery plan, retention policy, and restore drills.

## Controlled staging notes

- Use a reviewed image digest for `ATLAS_IMAGE`; the local Compose build tag is not an immutable deployment artifact.
- Inject `POSTGRES_PASSWORD`, `ATLAS_MIGRATION_PASSWORD`, `ATLAS_RUNTIME_PASSWORD`, and `ATLAS_MAINTENANCE_PASSWORD` from the host secret manager rather than storing them in a long-lived `.env` file where possible.
- Keep `ATLAS_BIND_ADDRESS=127.0.0.1` and terminate TLS at a trusted reverse proxy, or restrict the published port with a host firewall. Configure `ATLAS_TRUSTED_PROXY_CIDRS` only with verified exact immediate proxy networks.
- Run one Atlas replica for this MVP. Rate-limit state is in memory per process, and the webhook worker is designed for a single deployment rather than a horizontally scaled fleet.
- On `SIGTERM` or Compose stop, Atlas stops claiming webhook deliveries, drains HTTP requests, and gives in-flight delivery requests up to `ATLAS_WEBHOOK_SHUTDOWN_TIMEOUT` to finish. Compose allows 30 seconds before forcing the container down. A claim whose worker exits before recording an outcome remains `delivering` and becomes recoverable after `ATLAS_WEBHOOK_LEASE_DURATION`; this is at-least-once delivery, so duplicate receiver requests are possible around restarts and failures.
- Do not publish the PostgreSQL port. Use `docker compose exec` for operator access.
- Do not share `docker compose config` output when a populated environment is loaded; Compose renders environment values.
- Back up the database before upgrades. Run the explicit `atlas migrate` step before starting the new application image. Atlas does not run migrations at startup and does not run down migrations automatically.
- Review the pinned PostgreSQL image digest and Atlas image digest as part of dependency updates.
- The Distroless Atlas image has no shell or package manager. Use `docker exec` only with the Atlas binary's supported commands, such as `provision`, `migrate`, `db-check`, `healthcheck`, `provision-key`, and `webhook-retention`.
- This Compose topology does not provide HA, cross-host replication, automated failover, or a managed secrets store. Those require a platform-level deployment.
