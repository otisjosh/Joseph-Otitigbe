# Atlas MVP deployment guide

This guide runs Atlas and PostgreSQL as a two-service Docker Compose stack. It is intended for local development and a single-host controlled staging deployment, not for multi-region or high-availability production.

## Architecture

- `postgres` runs the pinned PostgreSQL 16 Alpine image with a named volume at `/var/lib/postgresql/data`.
- `atlas` is built from the repository `Dockerfile`, runs as UID/GID `65532`, and waits for the PostgreSQL health check before starting.
- Atlas applies its pending forward migrations transactionally during startup. The migration runner uses a PostgreSQL advisory lock, so concurrent startup attempts are serialized.
- PostgreSQL is not published to the host. Atlas is the only exposed service, and its host binding defaults to `127.0.0.1`.
- Atlas health checks call its own `/readyz` endpoint through the `atlas healthcheck` command. `/healthz` remains a lightweight liveness probe.
- Atlas serves the built React admin dashboard from `/admin/`; the image embeds the assets and requires no extra frontend service.
- Compose rotates container logs with bounded `json-file` settings.

## Prerequisites

- Docker Engine with the Compose v2 plugin.
- `curl` for probe verification.
- `jq` for the examples that read JSON.
- `openssl` to generate a database password.

## Configure the stack

From the repository root:

```sh
cp .env.example .env
chmod 600 .env
openssl rand -base64 32
```

Put the generated value in `POSTGRES_PASSWORD` in `.env`. Do not commit `.env`; it is ignored by Git and excluded from the Docker build context. Compose treats `$` specially in `.env` values; the generated base64 value avoids it. If you choose another password, escape `$` as `$$` or use Compose's quoting rules.

Important variables:

| Variable | Required | Default | Purpose |
| --- | --- | --- | --- |
| `POSTGRES_PASSWORD` | Yes | none | PostgreSQL password. Compose also passes it to Atlas as `PGPASSWORD`; it is not placed in `DATABASE_URL`. |
| `POSTGRES_DB` | No | `atlas` | Database created by PostgreSQL and used by Atlas. |
| `POSTGRES_USER` | No | `atlas` | PostgreSQL role created by PostgreSQL and used by Atlas. |
| `COMPOSE_PROJECT_NAME` | No | `atlas` | Compose project and volume prefix. |
| `ATLAS_BIND_ADDRESS` | No | `127.0.0.1` | Host address for the Atlas port. Keep localhost unless a firewall or trusted reverse proxy fronts the service. |
| `ATLAS_PORT` | No | `8080` | Published host port for Atlas. |
| `ATLAS_IMAGE` | No | `atlas:local` | Image tag Compose runs. A staging deployment can point this at a reviewed registry image. |
| `ATLAS_HEALTHCHECK_URL` | No | `http://127.0.0.1:8080/readyz` | URL used by the container health check. Change it only if the internal Atlas port changes. |
| `ATLAS_ADMIN_DIR` | No | `web/dist` | Directory containing the built admin dashboard assets. The image and a source checkout use the default. |
| `ATLAS_REQUIRE_HTTPS` | No | `false` | When `true`, redirect safe requests to HTTPS and reject insecure state-changing requests. |
| `ATLAS_PUBLIC_URL` | When HTTPS is required | none | Public HTTPS origin used for redirects; it must not contain credentials, a path, a query, or a fragment. |
| `ATLAS_TRUSTED_PROXY_CIDRS` | No | none | Comma-separated CIDRs of reverse proxies whose `X-Forwarded-Proto` header is trusted. When empty, Atlas ignores forwarded protocol headers from every peer. |
| `ATLAS_MAX_CONCURRENT_REQUESTS` | No | `256` | Bounded in-flight request limit. |
| `ATLAS_RATE_LIMIT_PER_KEY` | No | `120` | Per-key fixed-window limit; `0` disables it. |
| `ATLAS_RATE_LIMIT_PER_IP` | No | `600` | Per-source-address fixed-window limit; `0` disables it. |
| `ATLAS_RATE_LIMIT_WINDOW` | No | `1m` | Fixed-window duration. |
| `ATLAS_RATE_LIMIT_MAX_CLIENTS` | No | `10000` | Bounded identity-table capacity. |

Compose constructs this non-secret connection string:

```text
postgres://<POSTGRES_USER>@postgres:5432/<POSTGRES_DB>?sslmode=disable
```

`POSTGRES_PASSWORD` is supplied separately as `PGPASSWORD`. Atlas does not log the connection URL, password, request headers, or request bodies. Keep `POSTGRES_USER` and `POSTGRES_DB` to simple URL-safe identifiers; otherwise URL-encode them in the connection string. PostgreSQL runs only on the private Compose network, so `sslmode=disable` is appropriate for this single-host MVP topology. Do not expose PostgreSQL directly; use `docker compose exec` for operator access.

## Start the complete application

```sh
docker compose up -d --build
docker compose ps
docker compose logs -f atlas
```

Expected state: `postgres` is `healthy`, then `atlas` starts and becomes `healthy`. Atlas will not start before PostgreSQL passes its health check.

Verify the public probes:

```sh
curl -fsS http://127.0.0.1:8080/healthz
curl -fsS http://127.0.0.1:8080/readyz
```

`/healthz` returns an empty `200`. `/readyz` returns `{"status":"ready"}` when PostgreSQL is reachable. If `/healthz` succeeds but `/readyz` returns `503`, the Atlas process is alive but its database ping failed.

## Admin dashboard

The image embeds the built React dashboard and Atlas serves it at `/admin/`; no additional frontend service or port is required:

```sh
curl -fsS http://127.0.0.1:8080/admin/ >/dev/null
```

Sign in with an administrator API key. Credentials stay in memory by default; the optional "Remember for this tab only" setting uses per-tab `sessionStorage`, never `localStorage`. API-key and webhook secrets are shown once in a temporary dialog and are not written to query caches or browser storage. Use a dedicated, expiring administrator key and do not share a browser profile for operator access.

The dashboard is a static SPA with a restrictive Content Security Policy. Atlas still authenticates every API request; the SPA does not create a server-side session or cookie. When deploying behind HTTPS, set `ATLAS_REQUIRE_HTTPS=true` and `ATLAS_PUBLIC_URL` to the public origin. Safe GET and HEAD requests are redirected; insecure state-changing requests are rejected.

Atlas trusts `X-Forwarded-Proto: https` only when the immediate peer is inside one of the CIDRs configured in `ATLAS_TRUSTED_PROXY_CIDRS`. Leave that variable empty when Atlas receives TLS directly or when forwarded headers are not used; forwarded protocol headers from every other peer are ignored. This is fail-closed: if the proxy is not configured, Atlas treats the request as plain HTTP and redirects or rejects it instead of accepting a spoofed header.

The reverse proxy must be the only network path to Atlas, and the Atlas port must not be reachable directly by clients. The proxy must overwrite or strip every client-supplied forwarding header before adding its own values. In particular, overwrite `X-Forwarded-Proto` with the actual client scheme and remove client-supplied `Forwarded`, `X-Forwarded-For`, `X-Forwarded-Host`, `X-Forwarded-Port`, and `X-Real-IP` values. For example, an nginx location can use:

```nginx
proxy_set_header X-Forwarded-Proto $scheme;
proxy_set_header Forwarded "";
proxy_set_header X-Forwarded-For $remote_addr;
proxy_set_header X-Forwarded-Host $host;
proxy_set_header X-Forwarded-Port $server_port;
proxy_set_header X-Real-IP $remote_addr;
```

Atlas currently reads only `X-Forwarded-Proto`; the other headers are overwritten to prevent a client-supplied value from confusing the proxy or a future upstream. Do not use `$proxy_add_x_forwarded_for` when the client can supply `X-Forwarded-For`.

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

## Stop and restart safely

Stop Atlas while keeping PostgreSQL and its data:

```sh
docker compose stop atlas
docker compose start atlas
```

Restart both services without deleting data:

```sh
docker compose restart
```

Stop and remove containers while preserving the named PostgreSQL volume:

```sh
docker compose down
```

Delete containers and the PostgreSQL volume:

```sh
docker compose down --volumes
```

The last command is destructive. It permanently deletes the local database. Take and verify a backup first.

Atlas handles `SIGTERM` by draining active HTTP requests for up to 10 seconds. Compose allows 15 seconds before forcing the container down; PostgreSQL gets 30 seconds for a clean shutdown.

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

Do not restore over the live database while Atlas is running. For disaster recovery, stop Atlas, restore into a fresh database or fresh volume, point `POSTGRES_DB` at the restored database if needed, start Atlas, and verify `/readyz` and a known record. Restore testing does not replace a documented recovery plan, retention policy, and restore drills.

## Controlled staging notes

- Use a reviewed image digest for `ATLAS_IMAGE`; the local Compose build tag is not an immutable deployment artifact.
- Inject `POSTGRES_PASSWORD` from the host secret manager rather than storing it in a long-lived `.env` file where possible.
- Keep `ATLAS_BIND_ADDRESS=127.0.0.1` and terminate TLS at a trusted reverse proxy, or restrict the published port with a host firewall.
- Run one Atlas replica for this MVP. Rate-limit state is in memory per process, and the webhook worker is designed for a single deployment rather than a horizontally scaled fleet.
- Do not publish the PostgreSQL port. Use `docker compose exec` for operator access.
- Do not share `docker compose config` output when a populated environment is loaded; Compose renders environment values.
- Back up the database before upgrades. Atlas applies forward migrations at startup and does not run down migrations automatically.
- Review the pinned PostgreSQL image digest and Atlas image digest as part of dependency updates.
- The Distroless Atlas image has no shell or package manager. Use `docker exec` only with the Atlas binary's supported commands, such as `healthcheck` and `provision-key`.
- This Compose topology does not provide HA, cross-host replication, automated failover, or a managed secrets store. Those require a platform-level deployment.
