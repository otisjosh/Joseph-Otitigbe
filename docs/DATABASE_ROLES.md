# PostgreSQL role model

Atlas uses four PostgreSQL roles. The split keeps migration authority away from
the long-running HTTP process, keeps the bootstrap credentials out of the
migration, runtime, and maintenance containers, and gives scheduled retention
cleanup only the delivery-table privileges it needs.

| Role | Purpose | Required privileges |
| --- | --- | --- |
| bootstrap | Creates roles and performs the one-time ownership transfer. | Owns the database and application objects, or is a superuser. Never used by the runtime. |
| migration | Runs `atlas migrate` and owns the application tables and sequences. | `CONNECT`, schema `USAGE` and `CREATE`, ownership of every application table and sequence. No `SUPERUSER`, `CREATEDB`, `CREATEROLE`, `REPLICATION`, `BYPASSRLS`, `INHERIT`, database `CREATE`, or database `TEMPORARY`. |
| runtime | Serves HTTP requests and `provision-key`. | `CONNECT`, schema `USAGE`, exactly the table privileges in `internal/postgres/privileges.go`, and sequence `USAGE`. No DDL, no ownership, no migration-ledger writes, no `TEMPORARY`, and no role memberships. |
| maintenance | Runs `atlas webhook-retention`. | `CONNECT`, schema `USAGE`, `SELECT` and `DELETE` on `atlas_webhook_deliveries`, and `SELECT` on `atlas_schema_migrations`. No `INSERT`/`UPDATE` on deliveries, no other table or sequence access, no DDL, no ownership, no `TEMPORARY`, and no role memberships. |

All roles are created with `NOINHERIT`. A runtime role with any membership, or a
migration role with administrative attributes, fails startup and `atlas db-check`.
The maintenance command verifies its identity and exact ACL before deleting.

## Connection settings

Use separate settings for each connection. `migrate` never falls back to
`DATABASE_URL`.

| Setting | Used by |
| --- | --- |
| `ATLAS_BOOTSTRAP_DATABASE_URL` | `atlas provision` |
| `ATLAS_MIGRATION_DATABASE_URL` | `atlas migrate` |
| `DATABASE_URL` | the HTTP server, `atlas provision-key`, and `atlas db-check` |
| `ATLAS_MAINTENANCE_DATABASE_URL` | `atlas webhook-retention` only |
| `ATLAS_DATABASE_SSL_MODE` | all Atlas database connections |
| `ATLAS_DATABASE_CA_CERT` | all Atlas database connections using `verify-full` |
| `ATLAS_DB_POOL_MAX_CONNS` | all Atlas database connections |
| `ATLAS_DB_POOL_MIN_CONNS` | all Atlas database connections |
| `ATLAS_DB_POOL_MAX_CONN_LIFETIME` | all Atlas database connections |
| `ATLAS_DB_POOL_MAX_CONN_IDLE_TIME` | all Atlas database connections |
| `ATLAS_DB_POOL_HEALTH_CHECK_PERIOD` | all Atlas database connections |
| `ATLAS_DB_CONNECT_TIMEOUT` | all Atlas database connections |

The role names are configured with `ATLAS_BOOTSTRAP_ROLE`,
`ATLAS_MIGRATION_ROLE`, `ATLAS_RUNTIME_ROLE`, and `ATLAS_MAINTENANCE_ROLE`.
They must be four different role names. `ATLAS_DATABASE_NAME` must match the
database in each URL. Passwords can be supplied by the URL or by `PGPASSWORD`;
never commit a populated URL or environment file.

### PostgreSQL TLS

`ATLAS_DATABASE_SSL_MODE` is applied to every Atlas database connection, not
only to the runtime URL. It accepts `verify-full` and `disable`; an unset value
defaults to `verify-full`. `verify-full` loads the trusted CA certificate from
the `ATLAS_DATABASE_CA_CERT` environment value as PEM data, verifies the server
certificate chain, and verifies the server hostname from the connection URL. It
never falls back to an unverified or plaintext connection.

`ATLAS_DATABASE_CA_CERT` must contain the CA certificate PEM itself, not a file
path. Supply it through the deployment secret manager or encrypted environment
configuration; never commit it. Missing, unreadable, malformed, or non-CA
certificate data fails configuration before a connection is attempted. The same
TLS policy applies to `DATABASE_URL`, `ATLAS_MIGRATION_DATABASE_URL`, and
`ATLAS_BOOTSTRAP_DATABASE_URL`, preserving the separate role credentials.

`disable` is only for local PostgreSQL reachable on a controlled network such as
the private Compose network. It is not a production option. A URL
`sslmode=disable` does not override the environment TLS mode.

### PostgreSQL connection pool

The pool settings are shared by every database command and do not change role
separation. Defaults are `MAX_CONNS=5`, `MIN_CONNS=0`, `MAX_CONN_LIFETIME=30m`,
`MAX_CONN_IDLE_TIME=5m`, `HEALTH_CHECK_PERIOD=30s`, and
`CONNECT_TIMEOUT=5s`. The maximum is per Atlas process; for one application
instance the runtime budget is five connections. Keep `MIN_CONNS=0` unless idle
connections are demonstrably necessary. Size the pool against the managed
database connection limit and reserve capacity for migration, provisioning,
`db-check`, administration, monitoring, and headroom. Environment pool values
override `pool_*` URL parameters. See [DEPLOYMENT.md](DEPLOYMENT.md#postgresql-connection-pool).

## Fresh installation

```sh
export ATLAS_DATABASE_SSL_MODE=disable # local PostgreSQL only
export ATLAS_DB_POOL_MAX_CONNS=5
export ATLAS_DB_POOL_MIN_CONNS=0
export ATLAS_DB_POOL_MAX_CONN_LIFETIME=30m
export ATLAS_DB_POOL_MAX_CONN_IDLE_TIME=5m
export ATLAS_DB_POOL_HEALTH_CHECK_PERIOD=30s
export ATLAS_DB_CONNECT_TIMEOUT=5s
export ATLAS_BOOTSTRAP_DATABASE_URL='postgres://atlas:<bootstrap-password>@localhost:5432/atlas?sslmode=disable'
export ATLAS_MIGRATION_DATABASE_URL='postgres://atlas_migrator:<migration-password>@localhost:5432/atlas?sslmode=disable'
export DATABASE_URL='postgres://atlas_runtime:<runtime-password>@localhost:5432/atlas?sslmode=disable'
export ATLAS_MAINTENANCE_DATABASE_URL='postgres://atlas_maintenance:<maintenance-password>@localhost:5432/atlas?sslmode=disable'
export ATLAS_BOOTSTRAP_ROLE=atlas
export ATLAS_MIGRATION_ROLE=atlas_migrator
export ATLAS_RUNTIME_ROLE=atlas_runtime
export ATLAS_MAINTENANCE_ROLE=atlas_maintenance
export ATLAS_DATABASE_NAME=atlas
export ATLAS_MIGRATION_PASSWORD='<migration-password>'
export ATLAS_RUNTIME_PASSWORD='<runtime-password>'
export ATLAS_MAINTENANCE_PASSWORD='<maintenance-password>'

go run ./cmd/atlas provision
go run ./cmd/atlas migrate
go run ./cmd/atlas db-check
go run ./cmd/atlas provision-key --name initial-admin --role admin
go run ./cmd/atlas webhook-retention
```

`provision` with `ATLAS_PROVISION_MODE=fresh` refuses to continue if any
application table already exists. Use `upgrade` for an existing database and
for idempotent restarts.

## Existing database upgrade

Take and verify a backup first. Then stop the application, run the provisioning
and migration commands with the new image, and start the application again:

```sh
export ATLAS_PROVISION_MODE=upgrade
go run ./cmd/atlas provision
go run ./cmd/atlas migrate
go run ./cmd/atlas db-check
```

`provision` creates missing roles, sets role attributes, applies the database and
schema privilege model, and transfers ownership. It revokes database `TEMPORARY`
and `CREATE` from `PUBLIC`, but revokes only `CREATE` on schema `public` from
`PUBLIC`; `PUBLIC` schema `USAGE` remains available to unrelated roles. It
removes direct migration/runtime/maintenance schema privileges before granting
explicit `USAGE` to all three login roles and `CREATE` to the migration role.
It never resets an existing role password. It also removes unexpected migration-role memberships,
preserves an unavoidable bootstrap creator `ADMIN` membership, and disables
bootstrap `SET` access where PostgreSQL permissions allow it. If that access
cannot be disabled, provisioning fails rather than reporting a false success.

### Ownership transfer procedure

The code performs the following procedure inside one transaction. A manual
operator can use the same ordering.

1. Connect as the bootstrap role. Verify the current owner of every object:

   ```sql
   SELECT c.relname, c.relkind, pg_get_userbyid(c.relowner) AS owner
   FROM pg_class c
   JOIN pg_namespace n ON n.oid = c.relnamespace
   WHERE n.nspname = 'public'
     AND c.relkind IN ('r', 'S')
   ORDER BY c.relkind, c.relname;
   ```

   The target owner for every application table, the migration ledger
   (`atlas_schema_migrations`), and every application sequence is the migration
   role. The `public` schema and the database remain owned by the bootstrap
   role; the migration role receives schema `CREATE`, not schema ownership.

2. The bootstrap role must be able to `SET ROLE` to each current owner, or be a
   superuser. If it cannot, provisioning fails before committing and the
   transaction rolls back all role, grant, and ownership changes.

3. For each current owner, provisioning temporarily enables the membership
   needed for PostgreSQL's `ALTER ... OWNER TO` requirement:

   ```sql
   GRANT <migration_role> TO <current_owner>
     WITH ADMIN FALSE, INHERIT FALSE, SET TRUE;
   GRANT USAGE ON SCHEMA public TO <current_owner>; -- only when missing
   ```

   It then assumes the current owner and transfers every object it owns:

   ```sql
   SET LOCAL ROLE <current_owner>;
   ALTER TABLE public.<table> OWNER TO <migration_role>;
   ALTER SEQUENCE public.<sequence> OWNER TO <migration_role>;
   RESET ROLE;
   ```

   The bootstrap role must not become the final owner. It may temporarily
   assume an existing owner to execute the transfer. After the transfer,
   provisioning revokes the temporary membership and temporary schema `USAGE`,
   preserving any membership that existed before provisioning. It verifies that
   every application table and sequence is finally owned by the migration role.

   PostgreSQL records the creating role as an `ADMIN` member of a new role. A
   non-superuser bootstrap cannot remove a creator membership whose grantor is
   recorded as the bootstrap superuser. Provisioning preserves that unavoidable
   `ADMIN` membership and independently updates `SET` with:

   ```sql
   GRANT <migration_role> TO <bootstrap_role>
     WITH ADMIN <existing_admin>, INHERIT <existing_inherit>, SET FALSE;
   ```

   It verifies every bootstrap membership row has `set_option = false` and, for
   a non-superuser bootstrap, verifies
   `pg_has_role(<bootstrap_role>, <migration_role>, 'SET') = false`. A superuser
   always has inherent `SET` capability, so its catalog state is verified
   instead. If a non-superuser bootstrap cannot update a `SET`-enabled
   membership because its grantor is another role, provisioning fails rather
   than claiming that `SET` was removed. Repeat provisioning preserves the
   creator `ADMIN` membership with `SET` disabled.

4. Apply the privilege order explicitly:

   ```sql
   REVOKE TEMPORARY, CREATE ON DATABASE <database> FROM PUBLIC;
   REVOKE ALL PRIVILEGES ON DATABASE <database> FROM <migration_role>, <runtime_role>;
   GRANT CONNECT ON DATABASE <database> TO <migration_role>, <runtime_role>;
   REVOKE CREATE ON SCHEMA public FROM PUBLIC;
   REVOKE ALL PRIVILEGES ON SCHEMA public FROM <migration_role>, <runtime_role>;
   GRANT USAGE ON SCHEMA public TO <migration_role>, <runtime_role>;
   GRANT CREATE ON SCHEMA public TO <migration_role>;
   ```

   Revoke before granting. Runtime never receives schema `CREATE` or database
   `CREATE`/`TEMPORARY`. Only schema `CREATE` is revoked from `PUBLIC`; `PUBLIC`
   schema `USAGE` is preserved so unrelated roles in the database keep working.

   Revoking database `TEMPORARY` and `CREATE` from `PUBLIC` affects every role
   using that database, not only Atlas. Shared-database deployments require an
   explicit impact assessment before provisioning: unrelated users that relied
   on `PUBLIC` database `TEMPORARY` or `CREATE` will lose those capabilities.

5. Run `atlas migrate`. It discovers sequence names from `pg_depend` and the
   PostgreSQL catalogs; it does not assume names such as `<table>_id_seq`.
   After the migrations, `atlas migrate` reconciles the runtime ACL matrix and
   the dedicated maintenance ACL. The maintenance role receives only
   `SELECT, DELETE` on `atlas_webhook_deliveries` and `SELECT` on
   `atlas_schema_migrations`.

6. Run `atlas db-check` with the runtime URL. It uses effective privilege
   functions (`has_table_privilege`, `has_sequence_privilege`,
   `has_schema_privilege`, and `has_database_privilege`), not only direct
   grants. It fails if `PUBLIC` still confers `TEMPORARY`, if the runtime role
   owns an object, if it has a membership, or if an unexpected table/sequence
   is reachable.

## Maintenance ACL and existing installations

`atlas provision` creates `atlas_maintenance` as a login role with the same
`NOSUPERUSER NOCREATEDB NOCREATEROLE NOBYPASSRLS NOINHERIT` attributes as the
other login roles. It receives database `CONNECT` and schema `USAGE`, never
schema `CREATE`. After migrations, `atlas migrate` grants only:

```sql
GRANT SELECT, DELETE ON atlas_webhook_deliveries TO atlas_maintenance;
GRANT SELECT ON atlas_schema_migrations TO atlas_maintenance;
```

The maintenance password is supplied to `atlas provision` as
`ATLAS_MAINTENANCE_PASSWORD` and to the cleanup command through
`ATLAS_MAINTENANCE_DATABASE_URL` or `PGPASSWORD`. It is not supplied to the
runtime or migration containers. Existing installations should run
`ATLAS_PROVISION_MODE=upgrade atlas provision`, then `atlas migrate`, before
running `atlas webhook-retention`. Provisioning is idempotent and preserves the
existing role password. The runtime role never receives `DELETE` on webhook
deliveries.

`atlas webhook-retention` verifies `current_user`, database identity, role
attributes, zero memberships, schema/database authority, exact delivery and
ledger privileges, and no access to unrelated tables or sequences. If the role
is over-privileged or under-provisioned, the command exits nonzero without
deleting rows.

## Runtime ACL enforcement for future migrations

`runtimeTablePrivileges` in `internal/postgres/privileges.go` is the source of
truth. For a new table:

1. Add its exact runtime privileges to that manifest.
2. Add the migration and its sequence, if any, to the migration set.
3. Do not use `ALTER DEFAULT PRIVILEGES ... GRANT ...` for runtime DML. There is
   no broad default DML grant in this repository.
4. Run `atlas migrate`. `ReconcileRuntimePrivileges` revokes PUBLIC and direct
   runtime privileges, then grants only the manifest entries for that table and
   `USAGE` for its discovered sequences.
5. Run `atlas db-check`. An unknown table in the application schema fails the
   check until it is added to the manifest and granted explicitly.

The runtime role can insert records and API keys, but it cannot create or alter
tables, truncate tables, write the migration ledger, create temporary objects,
or assume the migration role. These are covered by integration tests in
`internal/postgres/privileges_integration_test.go` and
`cmd/atlas/schema_integration_test.go`.

### PUBLIC privilege impact on Atlas application objects

`ReconcileRuntimePrivileges` runs during `atlas migrate` and applies the runtime
ACL matrix to existing Atlas application tables and sequences. Before applying
the intended grants, it explicitly revokes all privileges granted through
`PUBLIC` on each Atlas application table and each discovered application
sequence. This affects shared databases:

- **Atlas application tables:** `PUBLIC` privileges are revoked from every Atlas
  application table. An unrelated database role that previously relied on a
  custom `PUBLIC` grant to read or modify those tables loses that access.
- **Atlas application sequences:** `PUBLIC` privileges are also revoked from
  every Atlas application sequence. Unrelated roles relying on `PUBLIC`
  sequence privileges lose that access.
- **Direct grants:** Explicit privileges granted directly to unrelated roles
  are not intentionally revoked by this reconciliation. They remain in place
  unless a separate operation changes them.
- **Deployment impact:** Operators must inspect existing `PUBLIC` grants on
  Atlas application tables and sequences and identify every external
  application, reporting tool, or database role that depends on them before
  running provisioning against an existing shared database. Move required
  access to explicit grants before migration, or adjust the deployment, because
  the reconciliation will remove the `PUBLIC` path.

This object-level revocation is separate from the database and schema changes:
`PUBLIC` database `TEMPORARY` and `CREATE` remain revoked, `PUBLIC` schema
`CREATE` remains revoked, and `PUBLIC` schema `USAGE` remains available.
`atlas_migrator` and `atlas_runtime` keep their explicit schema `USAGE` grants.

## Troubleshooting

- `migration_privileges_invalid`: the migration URL is not connected as the
  configured migration role, the role has an administrative attribute or
  `INHERIT`, or the application objects are owned by another role. Run
  `atlas provision` in `upgrade` mode as the bootstrap role.
- `database_acl_check_failed`: the runtime role has a missing or extra
  privilege, a membership, or `PUBLIC` still grants `TEMPORARY`. Run
  `atlas migrate` to reconcile, then `atlas db-check`.
- `current_database ... does not match`: `ATLAS_DATABASE_NAME` does not match
  the database in the URL.
