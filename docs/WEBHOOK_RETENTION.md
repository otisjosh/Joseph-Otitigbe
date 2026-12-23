# Webhook delivery retention

Atlas keeps terminal webhook delivery records long enough to investigate delivery history and then deletes them through a dedicated maintenance command. The command does not change delivery, retry, signing, replay, or public HTTP behavior.

## Approved retention policy

| Delivery status | Timestamp used for retention | Retention |
| --- | --- | --- |
| `succeeded` | `delivered_at`, set when the worker records success | 90 days |
| `failed` | `updated_at`, set when the delivery enters its final failed state | 180 days |
| `pending` | none | Never deleted automatically |
| `delivering` | none | Never deleted automatically, including when its claim lease has expired |

Audit events and webhook endpoints are out of scope. The cleanup command only deletes rows from `atlas_webhook_deliveries`.

## Command

Run the command with the dedicated maintenance credentials:

```sh
ATLAS_MAINTENANCE_DATABASE_URL='postgres://atlas_maintenance:<password>@<host>:5432/<database>?sslmode=verify-full' \
ATLAS_DATABASE_SSL_MODE=verify-full \
ATLAS_DATABASE_CA_CERT="$(cat /run/secrets/postgres-ca.pem)" \
ATLAS_MAINTENANCE_ROLE=atlas_maintenance \
ATLAS_DATABASE_NAME=atlas \
/atlas webhook-retention
```

The command:

1. Opens PostgreSQL through the shared explicit TLS and connection-pool policy.
2. Verifies the database schema is version 17 or the version supported by the running image.
3. Verifies the connected identity has only the maintenance ACL.
4. Deletes eligible rows in transactions of at most 500 rows per batch.
5. Stops after `ATLAS_WEBHOOK_RETENTION_MAX_BATCHES` batches, or when no eligible rows remain.
6. Emits `webhook_retention_completed` with `execution_count`, `outcome`, `limit_reached`, `succeeded_deleted`, `failed_deleted`, `total_deleted`, `batches`, and `duration_ms`.
7. Exits nonzero on configuration, TLS, schema, privilege, or database failure.

A canceled execution rolls back its current transaction. Every earlier committed batch remains valid, and running the command again continues from the remaining eligible rows. Repeated executions therefore make progress without duplicate deletion.

The command logs operational events only. It does not log payloads, webhook secrets, delivery URLs, row contents, or database passwords.

## Configuration

| Variable | Default | Meaning |
| --- | --- | --- |
| `ATLAS_MAINTENANCE_DATABASE_URL` | required | Maintenance-role connection URL. It never falls back to `DATABASE_URL`. |
| `ATLAS_MAINTENANCE_ROLE` | `atlas_maintenance` | Role expected in the maintenance URL. |
| `ATLAS_DATABASE_NAME` | `atlas` | Database name checked against the connection. |
| `ATLAS_WEBHOOK_RETENTION_BATCH_SIZE` | `500` | Rows per transaction; hard maximum 500. |
| `ATLAS_WEBHOOK_RETENTION_MAX_BATCHES` | `100` | Per-run database-load bound; maximum 1000. |
| `ATLAS_WEBHOOK_RETENTION_TIMEOUT` | `5m` | Whole-command execution timeout; 1s–1h. |
| `ATLAS_DATABASE_SSL_MODE` | `verify-full` | Shared TLS policy. Production must use `verify-full`. |
| `ATLAS_DATABASE_CA_CERT` | with `verify-full` | PEM contents of the trusted PostgreSQL CA. |
| `ATLAS_DB_POOL_*` | existing defaults | Shared pool policy. The maintenance process uses a small bounded pool. |

A run that reaches the batch limit logs `webhook_retention_batch_limit_reached` with `execution_count`, `outcome`, `limit_reached`, `max_batches`, and `batch_size` but exits successfully. The next daily run continues the backlog. If the backlog consistently reaches the limit, raise `ATLAS_WEBHOOK_RETENTION_MAX_BATCHES` within its bound or run the command manually after reviewing database load. Do not raise its hard maximum to work around an operational problem.

Failure events (`webhook_retention_failed`, `webhook_retention_configuration_invalid`, `webhook_retention_privileges_invalid`, and `webhook_retention_schema_incompatible`) include `execution_count=1` and `outcome=failed`. See [OBSERVABILITY.md](OBSERVABILITY.md#maintenance-command) for log-based collection and the metrics that are not available from this short-lived process.

## Database maintenance role

A dedicated `atlas_maintenance` login role is provisioned separately from the bootstrap, migration, and runtime roles. It has:

- `CONNECT` on the Atlas database.
- `USAGE` on the application schema.
- `SELECT` and `DELETE` on `atlas_webhook_deliveries`.
- `SELECT` on `atlas_schema_migrations`.

It has no `INSERT` or `UPDATE` on deliveries, no `DELETE` on the migration ledger, no access to records, audit events, API keys, endpoints, or idempotency rows, no schema `CREATE`, no database `CREATE` or `TEMPORARY`, no role memberships, and no administrative attributes.

Before each cleanup, the command verifies every explicit relation and column ACL in every non-system schema. This includes ordinary tables, partitioned tables, views, materialized views, foreign tables, and sequences, as well as `PUBLIC` grants, grant options, relation/schema ownership, and schema `USAGE` outside the application schema.

The role is created by `atlas provision`, and the ACLs for the known application relations are reconciled by `atlas migrate` after the schema exists. Reconciliation does not alter operator-created relations in the application schema; an unexpected grant on one is rejected by the pre-cleanup verification instead.

Provisioning is idempotent. For an existing installation, run `atlas provision` in `upgrade` mode and then `atlas migrate` with the new image before scheduling the command:

```sh
ATLAS_PROVISION_MODE=upgrade /atlas provision
/atlas migrate
```

The bootstrap password is supplied only to the one-shot provision process. The maintenance password is supplied only to the maintenance command. Neither is placed in the runtime service environment or connection URL.

## Local Compose

The opt-in `webhook-retention` service is not part of a normal `docker compose up`; it uses the `maintenance` profile and receives only maintenance-role credentials.

```sh
cp .env.example .env
# Populate the non-secret and secret values in .env using an approved secret source.
docker compose --profile maintenance run --rm webhook-retention
```

The Compose stack constructs the maintenance URL from the maintenance role and injects the password as `PGPASSWORD`. The Atlas runtime service receives neither the maintenance password nor the bootstrap password. The `webhook-retention` service waits for the one-shot `migrate` service, so the schema and maintenance ACL exist before it runs.

For local-only PostgreSQL on the private Compose network, `ATLAS_DATABASE_SSL_MODE=disable` is the explicit exception. Do not copy that setting to production.

## DigitalOcean App Platform schedule

Do not create or change DigitalOcean resources as part of this repository change. In the approved App Platform application, add a **scheduled job** component using the same reviewed Atlas image as the runtime. A daily schedule is:

```yaml
jobs:
  - name: webhook-retention
    kind: SCHEDULED
    image:
      registry_type: DOCR
      registry: registry.digitalocean.com
      repository: <approved-registry>/<approved-atlas-image>
      tag: <approved-tag>
    run_command: /atlas webhook-retention
    instance_count: 1
    instance_size_slug: <approved-small-job-size>
    schedule:
      cron: "0 3 * * *"
      time_zone: UTC
    envs:
      - key: ATLAS_MAINTENANCE_DATABASE_URL
        scope: RUN_TIME
        type: SECRET
        value: <maintenance-role-url>
      - key: ATLAS_MAINTENANCE_ROLE
        scope: RUN_TIME
        type: GENERAL
        value: atlas_maintenance
      - key: ATLAS_DATABASE_NAME
        scope: RUN_TIME
        type: GENERAL
        value: <database-name>
      - key: ATLAS_DATABASE_SSL_MODE
        scope: RUN_TIME
        type: GENERAL
        value: verify-full
      - key: ATLAS_DATABASE_CA_CERT
        scope: RUN_TIME
        type: SECRET
        value: <postgres-ca-pem>
      - key: ATLAS_WEBHOOK_RETENTION_BATCH_SIZE
        scope: RUN_TIME
        type: GENERAL
        value: "500"
      - key: ATLAS_WEBHOOK_RETENTION_MAX_BATCHES
        scope: RUN_TIME
        type: GENERAL
        value: "100"
      - key: ATLAS_WEBHOOK_RETENTION_TIMEOUT
        scope: RUN_TIME
        type: GENERAL
        value: 5m
```

App Platform scheduled jobs use a cron expression and timezone in the app spec. Confirm the image registry, instance size, region, VPC connectivity, and secret wiring against the actual approved App Platform application before applying the spec. Run the job manually once in staging, inspect `webhook_retention_completed`, and confirm that the runtime service environment does not contain `ATLAS_MAINTENANCE_DATABASE_URL`, `ATLAS_MAINTENANCE_PASSWORD`, or bootstrap credentials. The complete staging contract, including the maintenance-only environment and validation checks, is in [DIGITALOCEAN_STAGING.md](DIGITALOCEAN_STAGING.md).

## Query and index design

Migration 17 adds two partial indexes:

- `atlas_webhook_deliveries_retention_succeeded_idx` on `(delivered_at, id) WHERE status = 'succeeded'`.
- `atlas_webhook_deliveries_retention_failed_idx` on `(updated_at, id) WHERE status = 'failed'`.

The cleanup predicates order candidate rows by the same timestamp and `id`, so the planner can use an index-only scan for the candidate selection. Existing indexes cover pending due work, endpoint delivery listing, and claim expiry; they do not cover terminal retention predicates, which is why migration 17 is justified. The migration is a metadata/index build only and does not rewrite delivery rows. Concurrent index creation is not used by the existing migration runner; schedule the release window according to the normal migration plan for the table size.

## Concurrency and interruption

Each batch runs in its own transaction. The delete obtains PostgreSQL row locks, and the delete predicate is rechecked after any wait, so a concurrent replay cannot be deleted after it has moved a row back to `pending`. Cleanup only considers `succeeded` and `failed` rows; the worker claim loop considers `pending` and recoverable `delivering` rows. A cleanup process never deletes a claim awaiting recovery, even when its lease has expired.

If the process is interrupted after a batch commits, the next execution deletes only the rows that remain eligible. If it is interrupted during a batch, PostgreSQL rolls that batch back. There is no application-level cursor or checkpoint to corrupt.
