# Atlas – Enterprise Data Intelligence Platform

Atlas is a Go HTTP API for enterprise records, PostgreSQL persistence, API-key authentication, role-based authorization, audit events, and operational probes.

## Prerequisites

- Go 1.26.12 or newer.
- Node.js 22.12 or newer with npm 10.9.2 or newer to build the admin dashboard.
- PostgreSQL 16 for the supported CI and integration-test configuration.
- Docker Engine with the Compose v2 plugin for the complete local stack.
- Separate PostgreSQL bootstrap, migration, runtime, and webhook-maintenance roles. The migration role owns the application tables and sequences; the runtime role receives only the explicit DML and sequence privileges it needs; the maintenance role receives only the delivery-table privileges required for retention cleanup. See [docs/DATABASE_ROLES.md](docs/DATABASE_ROLES.md) and [docs/WEBHOOK_RETENTION.md](docs/WEBHOOK_RETENTION.md).

## PostgreSQL and environment setup

Install and start PostgreSQL 16 using your platform's package manager or approved development environment. Create a local database named `atlas` (for example, with `createdb atlas`) and a bootstrap role that owns it, according to your PostgreSQL installation.

Set the bootstrap, migration, runtime, and maintenance connection settings from your local environment or approved secret manager. The bootstrap, migration, runtime, and maintenance role names must be distinct; provisioning, migration, and server startup reject duplicate names. For direct `go run` processes, export values into the environment; Go does not load `.env` files automatically. For Docker Compose, copy `.env.example` to `.env`; Compose uses it for variable interpolation and passes passwords separately as `PGPASSWORD`, so passwords are not placed in URLs. Never commit populated environment files or credentials. See [docs/DATABASE_ROLES.md](docs/DATABASE_ROLES.md) for the role model and [docs/DEPLOYMENT.md](docs/DEPLOYMENT.md) for the complete Compose runbook.

```sh
export ATLAS_DATABASE_SSL_MODE='disable' # local PostgreSQL only; production uses verify-full
export ATLAS_BOOTSTRAP_DATABASE_URL='postgres://<bootstrap-user>:<password>@localhost:5432/atlas?sslmode=disable'
export ATLAS_MIGRATION_DATABASE_URL='postgres://atlas_migrator:<password>@localhost:5432/atlas?sslmode=disable'
export DATABASE_URL='postgres://atlas_runtime:<password>@localhost:5432/atlas?sslmode=disable'
export ATLAS_MAINTENANCE_DATABASE_URL='postgres://atlas_maintenance:<password>@localhost:5432/atlas?sslmode=disable'
export ATLAS_BOOTSTRAP_ROLE='<bootstrap-user>'
export ATLAS_MIGRATION_ROLE='atlas_migrator'
export ATLAS_RUNTIME_ROLE='atlas_runtime'
export ATLAS_MAINTENANCE_ROLE='atlas_maintenance'
export ATLAS_DATABASE_NAME='atlas'
export ATLAS_MIGRATION_PASSWORD='<migration-password>'
export ATLAS_RUNTIME_PASSWORD='<runtime-password>'
export ATLAS_MAINTENANCE_PASSWORD='<maintenance-password>'
export ATLAS_ADDR=':8080'
```

For a fresh database, create the roles and ownership model once, then migrate and verify:

```sh
go run ./cmd/atlas provision
go run ./cmd/atlas migrate
go run ./cmd/atlas db-check
go run ./cmd/atlas webhook-retention
```

Atlas also applies bounded request-abuse controls. Defaults are:

```dotenv
ATLAS_MAX_CONCURRENT_REQUESTS=256
ATLAS_RATE_LIMIT_PER_KEY=120
ATLAS_RATE_LIMIT_PER_IP=600
ATLAS_RATE_LIMIT_WINDOW=1m
ATLAS_RATE_LIMIT_MAX_CLIENTS=10000
```

The concurrency setting must be between 1 and 10,000. Per-key and per-IP limits can be disabled individually with `0`; the default window must be between 1 second and 24 hours. The client-table capacity is bounded to 1–100,000 entries per category. Invalid values stop startup with a setting-specific message that does not include the supplied value. Changes take effect after restarting Atlas; limits are not hot-reloaded.

Webhook worker lifecycle settings are independent of request rate limiting:

| Setting | Default | Purpose |
| --- | --- | --- |
| `ATLAS_WEBHOOK_POLL_INTERVAL` | `1s` | How often an idle worker looks for due deliveries. The accepted range is 100ms–1m. |
| `ATLAS_WEBHOOK_SHUTDOWN_TIMEOUT` | `10s` | How long an in-flight delivery may finish after shutdown begins. The accepted range is 1s–5m. |
| `ATLAS_WEBHOOK_LEASE_DURATION` | `5m` | How long a claimed delivery is owned before another worker may reclaim it. The accepted range is 30s–1h and it must not be shorter than the shutdown timeout. |

On shutdown Atlas stops claiming new deliveries, waits up to the shutdown timeout for already-running delivery requests, then cancels outstanding HTTP requests and leaves their committed claims to expire. A crashed or timed-out worker therefore does not permanently strand a delivery. Claims carry an ownership token, so a stale worker cannot complete or fail a delivery after another worker has reclaimed it. Delivery remains at least once: a process can terminate after the receiver accepts a request but before Atlas records success, so receivers must deduplicate by `X-Atlas-Delivery` or the event ID.

The resolved-client budget is applied to protected-route requests before authentication using one canonical client identity. When `ATLAS_TRUSTED_PROXY_CIDRS` is empty, that identity is the direct socket peer and all forwarding headers are ignored. When the immediate peer is in a configured trusted CIDR, Atlas traverses `X-Forwarded-For` from right to left: trusted proxy hops are skipped, the first valid untrusted address is used, and malformed entries before that address cause a safe fallback to the immediate peer. Malformed entries to the left of an already-resolved client are ignored. Atlas ignores `Forwarded` and `X-Real-IP`. `X-Forwarded-Proto` is accepted only from a trusted immediate peer, only as exactly one `http` or `https` value; ambiguous or multiple values do not satisfy HTTPS enforcement or produce HSTS. The proxy must overwrite both forwarding headers. If no usable client address is found, the peer address is used; malformed direct addresses share a single documented `unknown` fallback bucket. After the selector lookup and secret verification, the per-key budget is checked before the last-used/revocation recheck write; a rejected request never reaches authorization or a handler. When multiple clients connect through a proxy, configure the proxy trust correctly so they do not share its source-address budget. Rate state is in memory per Atlas process and does not coordinate across replicas. A full table rejects new identities with `429` until expired entries are cleaned; existing entries remain bounded and usable within their configured budgets. Health probes use reserved capacity separate from the normal request limit: up to 16 liveness handlers and up to 2 readiness checks can run concurrently. Readiness checks still use the existing two-second PostgreSQL ping timeout; excess health requests fail fast with 503 instead of starting unbounded database work.

## Application metrics

Atlas has an optional Prometheus-compatible metrics listener. It is disabled by default and is not served from the public API listener, so `/metrics` is not exposed unless you explicitly configure a separate address:

```dotenv
ATLAS_METRICS_ADDR=
ATLAS_METRICS_TOKEN=
ATLAS_METRICS_QUEUE_REFRESH_INTERVAL=30s
```

Use `ATLAS_METRICS_ADDR=127.0.0.1:9090` for local-only scraping. A non-loopback address requires `ATLAS_METRICS_TOKEN` to be set to a non-empty value of at least 16 characters; Prometheus sends it as `Authorization: Bearer <token>`. Keep the metrics listener on loopback or a private network interface, and do not expose it directly to the public internet. The normal API endpoint remains authenticated with Atlas API keys.

The endpoint exposes bounded HTTP request, PostgreSQL pool, webhook delivery, worker, and aggregate queue metrics. It does not label metrics with record IDs, endpoint IDs, delivery IDs, URLs, request bodies, API keys, webhook secrets, or database credentials. The maintenance command is a short-lived process and reports structured completion logs instead of pushing to the API registry.

See [docs/OBSERVABILITY.md](docs/OBSERVABILITY.md) for the full metric list, access model, Prometheus scrape example, alert suggestions, and current limitations.

Production PostgreSQL connections require TLS with certificate-chain and hostname verification. Set `ATLAS_DATABASE_SSL_MODE=verify-full` and put the provider's CA certificate PEM in `ATLAS_DATABASE_CA_CERT` through the approved secret manager or encrypted deployment configuration. Atlas loads the CA from that environment value, verifies the server certificate and hostname, and fails the connection on any verification error; it does not retry with a weaker TLS mode. The same policy applies to runtime and migration connections, and to provisioning, `db-check`, `provision-key`, and `webhook-retention`. `ATLAS_DATABASE_SSL_MODE` defaults to `verify-full`, so a missing CA stops startup rather than falling back to plaintext.

`ATLAS_DATABASE_SSL_MODE=disable` is an explicit local-development exception for PostgreSQL reachable only on the private Compose network. Do not use it for deployed databases. `sslmode=disable` in a URL does not override the TLS mode selected by `ATLAS_DATABASE_SSL_MODE`; Atlas applies the environment policy to every connection. See [docs/DEPLOYMENT.md](docs/DEPLOYMENT.md#postgresql-tls) for DigitalOcean Managed PostgreSQL configuration and the difference between `verify-full` and encryption-only modes. URL-encode reserved characters in connection credentials.

PostgreSQL pool behavior is explicit for every database command:

| Setting | Default | Purpose |
| --- | --- | --- |
| `ATLAS_DB_POOL_MAX_CONNS` | `5` | Maximum connections held by one Atlas process. |
| `ATLAS_DB_POOL_MIN_CONNS` | `0` | Minimum maintained connections. Keep at `0` unless measurements justify idle capacity. |
| `ATLAS_DB_POOL_MAX_CONN_LIFETIME` | `30m` | Maximum age of a pooled connection before it is replaced. |
| `ATLAS_DB_POOL_MAX_CONN_IDLE_TIME` | `5m` | Maximum time an idle connection may remain in the pool. |
| `ATLAS_DB_POOL_HEALTH_CHECK_PERIOD` | `30s` | Interval for pool health and minimum-connection checks. |
| `ATLAS_DB_CONNECT_TIMEOUT` | `5s` | Bound for establishing a connection and for pool liveness pings. |

The same values are applied to runtime, migration, provisioning, `db-check`, `provision-key`, and `webhook-retention` connections. Environment values override any `pool_*` parameters embedded in a connection URL. A URL cannot silently raise the pool limit or disable the configured lifecycle bounds. The initial deployment target is one Atlas application instance; the budget is:

`maximum application connections = ATLAS_DB_POOL_MAX_CONNS × number of Atlas instances`

With the default of 5 and one instance, the runtime budget is 5. Reserve additional capacity for the one-shot migration, provisioning, `db-check`, and retention-maintenance processes, administration, monitoring, and headroom. Do not size the pool from CPU count. When App Platform instances increase, recalculate the budget or reduce the per-instance limit; the defaults are not a performance claim and have not been validated against a production DigitalOcean deployment. See [docs/DEPLOYMENT.md](docs/DEPLOYMENT.md#postgresql-connection-pool) for the full sizing guidance.

## Database migrations

Atlas separates schema migration from application startup. Run the explicit migration command before starting the API, using the migration URL rather than the runtime URL:

```sh
go run ./cmd/atlas migrate
```

`atlas migrate` verifies that the connection is the configured migration role, applies pending forward migrations, and then reconciles the runtime ACL matrix. It never falls back to `DATABASE_URL`.

`atlas migrate` applies pending forward migrations in one transaction, records them in `atlas_schema_migrations`, verifies the resulting schema, logs the from/to version and duration, and exits non-zero on failure. A PostgreSQL advisory transaction lock serializes concurrent migration processes. SQL files are in `internal/postgres/migrations`; the runner executes only the ordered `.up.sql` files and never runs down migrations or automatically drops or rewrites existing tables.

The application and `provision-key` verify schema compatibility and the runtime privilege model; they do not execute migrations. This binary embeds migrations through version **17** and declares a compile-time compatibility range of **17–18**. It can start against schema 18 only because that range explicitly permits it; `atlas migrate` remains strict and refuses to run against schema 18 because it does not embed migration 18 SQL. Startup fails clearly if the database is older, newer than the compatibility maximum, missing a migration, or contains an unknown migration version. See [docs/SCHEMA_COMPATIBILITY.md](docs/SCHEMA_COMPATIBILITY.md) for the expand-contract and rollback policy.

Migration limits are independently configurable:

```dotenv
ATLAS_MIGRATION_TIMEOUT=10m
ATLAS_MIGRATION_LOCK_TIMEOUT=30s
ATLAS_MIGRATION_STATEMENT_TIMEOUT=10m
```

`ATLAS_MIGRATION_TIMEOUT` bounds the whole command. `ATLAS_MIGRATION_LOCK_TIMEOUT` bounds waiting for the advisory lock and other database locks. `ATLAS_MIGRATION_STATEMENT_TIMEOUT` bounds individual SQL statements. All values must be valid Go durations.

For a fresh database, create the database and bootstrap role, set the four connection URLs, run `atlas provision`, run `atlas migrate`, run `atlas db-check`, then start Atlas and provision the first administrator key. For an existing database, take and verify a backup, test the new image and migration against staging or a restored copy, run `atlas provision` in `upgrade` mode, run `atlas migrate`, then start the new application version. Provisioning revokes database `TEMPORARY` and `CREATE` from `PUBLIC`, so shared-database deployments need an explicit impact assessment for other users; it revokes only schema `CREATE` from `PUBLIC` and preserves `PUBLIC` schema `USAGE`. See [docs/DATABASE_ROLES.md](docs/DATABASE_ROLES.md#existing-database-upgrade) for the ownership-transfer procedure. Keep a restorable backup available; schema downgrade is not automated. The migration 8 down SQL drops `expires_at` and discards every configured expiry. The migration 9 down SQL deletes authentication audit events and drops the new metadata columns. The migration 12 down SQL drops `updated_at`. The migration 15 down SQL drops `atlas_idempotency_keys` and its stored replay responses. Migration 16 adds webhook delivery claim tokens and lease expiry. Migration 17 adds partial indexes for webhook delivery retention and is a forward-only index change. Do not run down migrations as routine rollback; coordinate a reviewed restore or explicit policy decision before downgrading.

If startup reports a schema above the compile-time compatibility maximum, the binary is too old for the database. Do not force it to start: deploy a tested compatible image or restore a compatible database. If startup reports an older or incomplete schema, run `atlas migrate` with the matching image and verify the migration ledger before retrying. An older migrator must not run against a newer schema; use a service-only application rollback or fix forward.

## Run Atlas locally

Apply migrations before starting the API or provisioning a key. The runtime role intentionally cannot run migrations:

```sh
go run ./cmd/atlas migrate
go run ./cmd/atlas db-check
```

Provision the first administrator key from an authorized operator shell:

```sh
go run ./cmd/atlas provision-key --name initial-admin --role admin
```

The command returns the plaintext API key once as JSON on stdout. Capture it directly into an approved secret manager. Do not paste the output into logs, tickets, or source control.

Start the HTTP API:

```sh
go run ./cmd/atlas
```

The server listens on `:8080` by default; set `ATLAS_ADDR` to change it. On SIGINT or SIGTERM, Atlas drains active HTTP requests before closing its PostgreSQL pool.

## Admin dashboard

Atlas serves a React and TypeScript single-page admin dashboard at `/admin/`. The dashboard uses the same API and administrator API keys as the HTTP API. Build its static assets before starting a source checkout:

```sh
cd web
npm ci
npm run build
cd ..
go run ./cmd/atlas
```

Open `http://127.0.0.1:8080/admin/` and sign in with an administrator key. The Docker image builds and embeds the dashboard automatically, so no separate frontend process is required. Set `ATLAS_ADMIN_DIR` only when the built assets live outside the default `web/dist` directory:

```sh
ATLAS_ADMIN_DIR=/srv/atlas-admin go run ./cmd/atlas
```

Dashboard credentials are held in memory by default. The login screen offers an explicit per-tab `sessionStorage` option for convenience; Atlas never writes the key to `localStorage`. The dashboard does not retain API-key, API-key-rotation, or webhook-secret response values in query caches or browser storage. Secrets appear only in a temporary modal and are cleared when it closes. Treat `sessionStorage` as readable by scripts on the same origin and use a dedicated, expiring administrator key for the dashboard.

When `ATLAS_REQUIRE_HTTPS=true`, set `ATLAS_PUBLIC_URL` to the public HTTPS origin. Atlas redirects safe GET and HEAD requests to HTTPS and rejects insecure state-changing requests; the dashboard uses relative API paths so it stays on the same origin. If TLS terminates at a reverse proxy, also set `ATLAS_TRUSTED_PROXY_CIDRS` to the exact source CIDRs of the trusted immediate proxy. Atlas ignores `X-Forwarded-For` and `X-Forwarded-Proto` from every other peer. The proxy must overwrite both headers and strip `Forwarded` and `X-Real-IP`; `X-Forwarded-Proto` must contain exactly one value. Do not use `0.0.0.0/0`, `::/0`, or broad private-network ranges. See [docs/DEPLOYMENT.md](docs/DEPLOYMENT.md#admin-dashboard) for deployment and proxy details.

## Run the complete stack with Docker Compose

The repository includes `compose.yaml` for Atlas and PostgreSQL. It creates a persistent PostgreSQL volume, runs a one-shot `provision` service to create the bootstrap/migration/runtime role model, runs a one-shot `migrate` service with the migration role, starts Atlas with the runtime role only after migration succeeds, runs Atlas as UID/GID `65532` with a read-only root filesystem and dropped capabilities, and health-checks Atlas through `/readyz`.

```sh
cp .env.example .env
chmod 600 .env
# Set POSTGRES_PASSWORD, ATLAS_MIGRATION_PASSWORD, and ATLAS_RUNTIME_PASSWORD in .env.
# Generate each independently with: openssl rand -base64 32
docker compose up -d --build
docker compose ps
curl -fsS http://127.0.0.1:8080/healthz
curl -fsS http://127.0.0.1:8080/readyz
```

PostgreSQL is not published to the host; only Atlas is bound, to `127.0.0.1:8080` by default. Provision the first administrator key with:

```sh
umask 077
docker compose exec -T atlas /atlas provision-key --name initial-admin --role admin > /tmp/atlas-admin.json
jq -r '.api_key' /tmp/atlas-admin.json
rm -f /tmp/atlas-admin.json
```

Store the one-time key in your approved secret manager. See [docs/DEPLOYMENT.md](docs/DEPLOYMENT.md) for variable descriptions, basic API operations, stop/restart behavior, backup and restore, and controlled staging guidance. The DigitalOcean App Platform staging contract is documented in [docs/DIGITALOCEAN_STAGING.md](docs/DIGITALOCEAN_STAGING.md).

## Run Atlas in Docker

Build the multi-stage image from the repository root:

```sh
docker build --pull -t atlas:local .
```

The runtime image contains the statically compiled Atlas binary on a minimal Distroless base and runs as UID/GID 65532. It has no shell or package manager. It includes a Docker health check that runs `/atlas healthcheck` against the local `/readyz` endpoint. Start the API with the runtime `DATABASE_URL` supplied by the host environment or your deployment's secret manager. Run `provision` and `migrate` first with their separate URLs:

```sh
docker run --rm --name atlas -p 8080:8080 \
  --read-only --cap-drop=ALL --security-opt=no-new-privileges \
  --env DATABASE_URL --env ATLAS_DATABASE_SSL_MODE --env ATLAS_DATABASE_CA_CERT \
  --env ATLAS_DB_POOL_MAX_CONNS --env ATLAS_DB_POOL_MIN_CONNS \
  --env ATLAS_DB_POOL_MAX_CONN_LIFETIME --env ATLAS_DB_POOL_MAX_CONN_IDLE_TIME \
  --env ATLAS_DB_POOL_HEALTH_CHECK_PERIOD --env ATLAS_DB_CONNECT_TIMEOUT \
  --env ATLAS_ADDR=0.0.0.0:8080 atlas:local
```

Do not put the database URL in the Dockerfile, image build arguments, shell history, or committed files. When PostgreSQL runs in Docker Compose, use its service name as the database host. From Docker Desktop, use the supported host gateway name when PostgreSQL runs on the host; container `localhost` refers to the Atlas container itself. Run the migration command once before starting the API container:

```sh
docker run --rm --env ATLAS_BOOTSTRAP_DATABASE_URL --env ATLAS_MIGRATION_DATABASE_URL \
  --env ATLAS_BOOTSTRAP_ROLE --env ATLAS_MIGRATION_ROLE --env ATLAS_RUNTIME_ROLE \
  --env ATLAS_DATABASE_NAME --env ATLAS_MIGRATION_PASSWORD --env ATLAS_RUNTIME_PASSWORD \
  --env ATLAS_DATABASE_SSL_MODE --env ATLAS_DATABASE_CA_CERT \
  --env ATLAS_DB_POOL_MAX_CONNS --env ATLAS_DB_POOL_MIN_CONNS \
  --env ATLAS_DB_POOL_MAX_CONN_LIFETIME --env ATLAS_DB_POOL_MAX_CONN_IDLE_TIME \
  --env ATLAS_DB_POOL_HEALTH_CHECK_PERIOD --env ATLAS_DB_CONNECT_TIMEOUT \
  --entrypoint /atlas atlas:local provision
docker run --rm --env ATLAS_MIGRATION_DATABASE_URL --env ATLAS_MIGRATION_ROLE \
  --env ATLAS_RUNTIME_ROLE --env ATLAS_DATABASE_NAME \
  --env ATLAS_DATABASE_SSL_MODE --env ATLAS_DATABASE_CA_CERT \
  --env ATLAS_DB_POOL_MAX_CONNS --env ATLAS_DB_POOL_MIN_CONNS \
  --env ATLAS_DB_POOL_MAX_CONN_LIFETIME --env ATLAS_DB_POOL_MAX_CONN_IDLE_TIME \
  --env ATLAS_DB_POOL_HEALTH_CHECK_PERIOD --env ATLAS_DB_CONNECT_TIMEOUT \
  --entrypoint /atlas atlas:local migrate
```

If you change `ATLAS_ADDR`, also set `ATLAS_HEALTHCHECK_URL` to the matching local probe URL.

To provision a key using the same image, run it as a one-shot command and capture stdout directly in an approved secret manager:

```sh
docker run --rm --env DATABASE_URL --env ATLAS_DATABASE_SSL_MODE --env ATLAS_DATABASE_CA_CERT \
  --env ATLAS_DB_POOL_MAX_CONNS --env ATLAS_DB_POOL_MIN_CONNS \
  --env ATLAS_DB_POOL_MAX_CONN_LIFETIME --env ATLAS_DB_POOL_MAX_CONN_IDLE_TIME \
  --env ATLAS_DB_POOL_HEALTH_CHECK_PERIOD --env ATLAS_DB_CONNECT_TIMEOUT \
  --entrypoint /atlas atlas:local provision-key --name initial-admin --role admin
```

Send SIGTERM for a graceful stop. Atlas drains active HTTP requests for up to 10 seconds before the database pool closes; configure the orchestrator's termination grace period to allow that interval.

## Database backup and restore

Use PostgreSQL 16 client tools and keep backup files in encrypted, access-controlled storage. For the Compose stack, use `docker compose exec` as shown in [docs/DEPLOYMENT.md](docs/DEPLOYMENT.md). This example creates a custom-format logical backup without ownership or ACL entries:

```sh
pg_dump --format=custom --no-owner --no-acl --file=atlas.backup "$DATABASE_URL"
```

Test restoration into a separately provisioned empty database, never over the live database:

```sh
pg_restore --dbname="$RESTORE_DATABASE_URL" --no-owner --no-acl atlas.backup
```

Do not add `--clean` or `--create` when performing a verification restore. After restoring, verify the migration table and data, run `atlas migrate` against the restored target to apply any pending migrations, then start Atlas and check `/readyz`. If the restored schema is newer than the running binary, startup will fail safely; deploy the matching application image instead of forcing it. Restore testing does not replace a documented recovery plan, encryption, retention, and restore drills.

## API contract and operations

- [API guide](docs/API.md)
- [OpenAPI 3.1 specification](docs/openapi.yaml)
- [Schema compatibility and rollback](docs/SCHEMA_COMPATIBILITY.md)
- `GET /healthz` is a public liveness probe and does not query PostgreSQL.
- `GET /readyz` is a public readiness probe with a two-second PostgreSQL ping timeout.
- Every request receives a generated `X-Request-ID` response header.
- `GET /records` supports case-insensitive search and filters, ascending or descending creation-time order, and opaque cursor pagination. `POST /records/bulk` creates up to 100 records atomically; an invalid or duplicate entry rolls back the whole batch. `POST /records` and `POST /records/bulk` accept an optional `Idempotency-Key` header so retries return the stored response without duplicating records, audit events, or webhook deliveries. `PATCH /records/{id}` updates name or email, and `DELETE /records/{id}` removes a record.
- `GET /audit-logs` supports action, resource type, actor key, outcome, and inclusive time-range filters alongside cursor pagination.
- `GET /api-keys` supports role and lifecycle-state filters plus ID-cursor pagination, so large key inventories can be inspected without loading every key at once. Admins can extend or clear an active key's expiry with `PATCH /api-keys/{id}/expiry` without rotating its secret.
- Admins can register webhook endpoints with `POST /webhooks`; `record.created`, `record.updated`, and `record.deleted` events are delivered with HMAC-SHA256 signatures and bounded retries. `PATCH /webhooks/{id}` updates a name, URL, event subscription, or active state without rotating the signing secret, and `POST /webhooks/{id}/rotate-secret` replaces the secret and returns it once.
- Failed or succeeded webhook deliveries can be replayed with `POST /webhooks/{id}/deliveries/{deliveryID}/replay`; the original event ID and payload are preserved for idempotent consumers.
- The webhook worker stops claiming during application shutdown, waits for in-flight requests up to `ATLAS_WEBHOOK_SHUTDOWN_TIMEOUT`, and leaves unfinished claims recoverable after `ATLAS_WEBHOOK_LEASE_DURATION`. Delivery is at least once; consumers must tolerate duplicates around crashes and restarts.
- `atlas webhook-retention` deletes successful deliveries after 90 days and finally failed deliveries after 180 days in bounded, idempotent batches. Pending and delivering rows are never deleted. See [docs/WEBHOOK_RETENTION.md](docs/WEBHOOK_RETENTION.md).
- Structured JSON logs include method, route template, status, duration, and request ID. Logs exclude raw paths, query strings, headers, request bodies, credentials, API keys, and record fields.

All API routes except the two public probes require a bearer API key. The `/admin/` static dashboard shell is public but contains no data; every API call it makes still requires an administrator key. Reader keys retrieve records; writer keys retrieve, create, update, and delete records; admins manage API keys, built-in roles, audit logs, and webhook endpoints. Permissions are predefined. The last active administrator cannot be revoked or downgraded. Admins can rotate keys with `POST /api-keys/{id}/rotate`; rotation atomically creates a new one-time credential and revokes its source key. The role and expiry are inherited unless explicitly replaced, and an expiry is never silently removed.

Successful record creation, update, and deletion, plus API-key creation, rotation, role changes, expiry changes, and revocations, are recorded transactionally in the audit table. Expiry changes are recorded as `api_key.expiry_changed` with the new timestamp or `none`. Webhook endpoint creation, update, secret rotation, and deactivation are also recorded, and webhook delivery replays are recorded as `webhook_delivery.replayed` with the delivery ID in details. Authentication attempts are also recorded as `authentication.attempt` events with an outcome, request ID, and bounded reason; successful events carry the key ID, while failures omit it. To keep failed-authentication floods from creating unbounded audit work, Atlas samples authentication events in memory at most once per identity per minute and tracks at most 10,000 identities; identities are never persisted. Audit events omit API keys, hashes, record names, emails, webhook URLs, and source addresses. Individual record reads are not recorded.

## Administrator recovery

If all administrator credentials are lost or compromised, an operator with authorized PostgreSQL access can provision a replacement directly from a trusted deployment checkout:

```sh
go run ./cmd/atlas provision-key --name recovered-admin --role admin
```

Store the one-time output in the approved secret manager, verify the new admin can authenticate, then revoke compromised keys through the API. This recovery path requires database operator access and does not expose or reset existing key secrets. If the database itself is unavailable, use the organization's PostgreSQL backup and access recovery process.

## OpenAPI validation

To validate the OpenAPI 3.1 document locally, install Node.js 22.12 or newer with npm 10.9.2 or newer, then run the same pinned Redocly CLI version used by CI:

```sh
npx --yes @redocly/cli@2.76.0 lint docs/openapi.yaml
```

The repository's `redocly.yaml` checks OpenAPI structure and references and treats invalid request, response, and schema examples as errors. CI runs this validation alongside the existing PostgreSQL 16 Go checks.

## Tests and static analysis

Set `DATABASE_URL` and `ATLAS_TEST_ADMIN_DATABASE_URL` to a PostgreSQL 16 test database and set `ATLAS_DATABASE_SSL_MODE=disable` for a trusted local test database before running the full suite. The admin URL is used to create per-test schemas and disposable databases; `DATABASE_URL` is the normal integration-test connection. Create `atlas_migrator`, `atlas_runtime`, and `atlas_maintenance` roles with `NOSUPERUSER NOCREATEDB NOCREATEROLE NOBYPASSRLS NOINHERIT`, grant the migration role schema `CREATE`, grant the maintenance role schema `USAGE`, and set `ATLAS_BOOTSTRAP_ROLE` (the test database owner, often `postgres`), `ATLAS_MIGRATION_ROLE`, `ATLAS_RUNTIME_ROLE`, `ATLAS_MAINTENANCE_ROLE`, `ATLAS_MIGRATION_PASSWORD`, `ATLAS_RUNTIME_PASSWORD`, and `ATLAS_MAINTENANCE_PASSWORD`. Integration tests skip when the URLs are unset. GitHub Actions provisions the roles and a disposable PostgreSQL 16 service.

```sh
go test ./cmd/... ./internal/...
go test -race ./cmd/... ./internal/...
go test -cover ./cmd/... ./internal/...
go vet ./cmd/... ./internal/...
```

The admin dashboard has its own Vitest and Testing Library suite. It covers authentication failure paths, memory-only credentials, secret non-caching, destructive confirmations, and page behavior:

```sh
cd web
npm ci
npm run lint
npm run build
npm run coverage
```

CI also regenerates `web/src/api/schema.d.ts` from the OpenAPI document and fails if the checked-in generated types differ.

Browser-level end-to-end tests use Playwright against the real Compose stack, the real admin SPA, and PostgreSQL. They cover administrator authentication and session behavior, records CRUD/search/pagination, API-key lifecycle, webhook endpoint inspection/replay, audit-log views, and dashboard security headers. See [web/e2e/README.md](web/e2e/README.md) for the disposable stack, fixture, and secret-handling instructions. The CI Docker job runs the same suite, verifies a real Atlas record survives a stack restart, and checks HTTP-to-HTTPS enforcement through the runtime configuration.

## Deployment troubleshooting

- **Startup reports missing or invalid `DATABASE_URL`:** provide a valid PostgreSQL connection string through the runtime environment or secret manager. Atlas does not load `.env` files automatically.
- **Startup cannot connect or schema verification fails:** check PostgreSQL 16 is reachable from the container network, the hostname is correct, TLS settings match the server, and the migration ledger is at the supported version. Run `atlas migrate` with the matching image if the schema is older or incomplete; deploy the matching newer image if the schema is newer. Application logs use safe event names and do not print the connection URL or driver diagnostics.
- **Container cannot connect to PostgreSQL on the host:** use the host gateway supported by your container runtime; `localhost` inside Atlas points to Atlas itself.
- **`/healthz` returns 200 while `/readyz` returns 503:** the process is alive but PostgreSQL ping failed. Inspect database/network availability and credentials through your approved secret-management workflow.
- **Port bind fails:** ensure `ATLAS_ADDR` is a valid `host:port` address and the port is available. It defaults to `:8080`.
- **Requests are interrupted during deployment:** configure at least 10 seconds of termination grace for Atlas to drain active requests before the pool closes.

## Security notes

API keys may be provisioned with an optional UTC expiry. Omitted or `NULL` expiry means the key does not expire, including existing keys. Expiry is enforced during authentication and expired keys are rejected before protected handlers. Rotation creates the replacement and revokes its source in one audited database transaction. The replacement keeps the source role and expiry unless an explicit role or future expiry is supplied; omitted or null expiry never clears a configured expiry. The last active administrator cannot be rotated to a non-admin role. Store the returned secret securely because it is shown only once. The HTTP server does not terminate TLS; deploy it behind a trusted HTTPS endpoint. The admin dashboard is a static SPA served under `/admin/` with a restrictive Content Security Policy; it still requires the same administrator API key and does not add a server-side session or cookie. When TLS terminates at a reverse proxy, `X-Forwarded-For` and `X-Forwarded-Proto` are trusted only from immediate peers in `ATLAS_TRUSTED_PROXY_CIDRS`; the proxy must overwrite both headers, strip `Forwarded` and `X-Real-IP`, and Atlas must not be directly reachable. Store database credentials and one-time API keys using approved secret-management tools. Authentication audit writes fail closed: if the audit insert cannot be committed, Atlas returns `503 authentication_unavailable` instead of serving the request. Per-identity sampling bounds audit writes during credential-stuffing attempts, and the sampling table is in memory per Atlas process. See [CONTRIBUTING.md](CONTRIBUTING.md) for contribution guidance.


## Supply-chain security checks

Pull requests and pushes to `main` or `feature/**` run the existing PostgreSQL 16 integration tests, race checks, coverage, vet, OpenAPI lint, and Docker non-root verification. The Docker job also validates `docker compose config`, starts the Compose stack with a disposable password, verifies the one-shot migration log and ledger, waits for `/readyz`, verifies liveness/readiness probes, runs the Playwright browser workflow, checks that a real Atlas record survives a `docker compose down`/`up` cycle without deleting the named volume, and verifies HTTP-to-HTTPS enforcement with a runtime Compose configuration. CI also runs:

- **govulncheck v1.1.4** against the Go packages. It reports vulnerabilities in dependencies that affect reachable code; a finding fails the job. Findings are reviewed and fixed or explicitly risk-assessed before merge; no vulnerability suppression file is used.
- **Trivy v0.76.2** against the built image, scanning OS packages and application libraries. HIGH and CRITICAL findings fail CI, including findings without an available fix. Findings are reviewed, the base/dependency is updated where possible, and any accepted risk must be documented through normal review. This scan is not proof that Atlas is vulnerability-free.

On a successful push to `main`, the separate `Publish Atlas Image` workflow builds the same Dockerfile once, publishes a DOCR image tagged with the full Git commit SHA, and records its immutable SHA-256 digest for reviewed staging and production promotion. See [docs/DIGITALOCEAN_STAGING.md](docs/DIGITALOCEAN_STAGING.md#docr-image-publishing-and-digest-promotion) for the required secret, repository variables, digest retrieval, and rollback procedure.

GitHub Actions are pinned to full upstream commit SHAs with release comments. The Go builder image is `golang:1.26.12-alpine@sha256:4d2cf55d41880773be5cf6ad35fbdd53d3555d44e476a7892594482eac973bbe`, pinned to its multi-architecture index digest. The dashboard builder is `node:24-alpine@sha256:deb5d6677935319519001805859a80efb24b45a7e9e291f574809f3b938eba6f`, also pinned to its multi-architecture index digest. The Go 1.26.12 patch release includes fixes for `net/http` advisories GO-2026-7049, GO-2026-7051, and GO-2026-7052; keep the CI `go-version` and builder image in step when applying future Go patch releases. The Distroless Debian 13 nonroot runtime is pinned to the upstream multi-architecture index digest `gcr.io/distroless/static-debian13:nonroot@sha256:8ce6dd87e9823c5b48dcfb2c8604714ccb351ce59607327bcc4957448da279b5`; its `linux/amd64` manifest is `sha256:89e00a7e78df216bcbf495e7f43135f03ddbd3e98024a4104731872d6c8cf3c6` and reports the nonroot user `65532`. Distroless publishes this image for amd64, arm64, arm, s390x, ppc64le, and riscv64; CI currently builds on GitHub-hosted amd64 runners. See the upstream [Distroless image list](https://github.com/GoogleContainerTools/distroless#what-images-are-available).

### Run scans locally

Use Go 1.26.12 or newer and Docker to match CI. Install the same pinned scanner versions, then run:

```sh
go install golang.org/x/vuln/cmd/govulncheck@v1.1.4
govulncheck ./cmd/... ./internal/...
docker build --pull --tag atlas:local .
```

Install the official Trivy CLI v0.76.2, then:

```sh
trivy image --scanners vuln --vuln-type os,library --severity HIGH,CRITICAL --ignore-unfixed=false --exit-code 1 atlas:local
```

The scanner reports selected severity findings and exits nonzero on them; no ignore policy is configured. Redocly validation and the Go checks are documented above.

### Dependency and image updates

Dependabot opens weekly update pull requests for Go modules, GitHub Actions, and Dockerfile image references. It does not auto-merge or apply dependency updates; review each diff, changelog, scanner output, tests, and compatibility before merging. When changing an image pin, verify the release and multi-platform manifest digest at the upstream registry, check supported architectures, update the adjacent version comment/documentation, then run the Docker build and Trivy scan. Do not replace a pinned reference with a moving tag without review.
