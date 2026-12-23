# Schema compatibility and rollback

Atlas separates two schema checks:

- **Application compatibility validation** runs during server startup,
  readiness/schema verification, and `atlas db-check`.
- **Strict migrator validation** runs only in `atlas migrate`.

The application may accept a schema that is newer than the migrations embedded
in its binary, but only when the compile-time compatibility policy explicitly
allows it. The migrator never applies SQL that is absent from its binary.

## Current policy

The policy is compiled into the binary and cannot be changed with an environment
variable.

```go
LatestSchemaVersion          = 17
MinCompatibleSchemaVersion   = 17
MaxCompatibleSchemaVersion   = 18

func CurrentSchemaCompatibility() SchemaCompatibility {
    return SchemaCompatibility{
        Minimum: MinCompatibleSchemaVersion,
        Maximum: MaxCompatibleSchemaVersion,
    }
}
```

The bounds are constants, and the accessor returns a value rather than shared
mutable state. Callers cannot widen the policy by changing the returned value.

This is a compatibility window for a binary whose newest embedded migration is
17. It can serve requests against schema 17 or schema 18. It cannot run
`atlas migrate` against schema 18, because it does not contain migration 18's
SQL.

## Application validation

The application validator:

1. Rejects an invalid range.
2. Rejects a schema below `Minimum` or above `Maximum`.
3. Requires a contiguous ledger from version 1 through the current version.
4. Rejects gaps, duplicates, invalid versions, and unordered entries.
5. Rejects unknown applied versions that fall within the binary's known
   migration range.
6. Requires every embedded migration up to the current version to be applied.
7. Accepts a version newer than the embedded migrations only when it is within
   the declared compatibility maximum.
8. Fails closed for an uninitialized, incomplete, unknown, or incompatible
   ledger.

An older application cannot verify SQL for a migration it does not embed. It
can verify that the ledger is contiguous and that the compile-time policy
permits the version. That permission is a tested release decision, not a runtime
configuration option.

## Migrator validation

`atlas migrate` remains strict:

1. Rejects a database newer than `LatestSchemaVersion`.
2. Rejects applied versions absent from the embedded migration list.
3. Rejects gaps and incomplete history.
4. Applies only migrations whose SQL is embedded in the binary.
5. Fails before modifying the database when the schema is newer than the
   migrator supports.

Do not use the application compatibility range to bypass the migrator check.
Do not use an older migrator against a newer schema.

## Expand-and-contract releases

Use additive, backward-compatible changes:

1. **Expand:** add nullable columns, new tables, indexes, or other structures
   that the old application can ignore.
2. **Compatibility release:** deploy an application version that has been tested
   against both the old and new schema versions and declares both in its
   compile-time range.
3. **Migrate:** apply the additive migration with the new binary's pre-deploy
   migration job.
4. **Deploy:** deploy the application version that uses the new structures.
5. **Stabilize:** observe errors, queue behavior, database load, and rollback
   readiness.
6. **Contract:** remove old structures only in a later, separately reviewed
   release after the rollback window. Contract migrations are incompatible with
   older application binaries.

Do not combine a destructive contract with the release that first stops using
the old structure. Do not add a required column without a staged default or
backfill. Do not run down migrations automatically in production.

## Rollback rules

| Situation | Application rollback |
| --- | --- |
| Schema unchanged and previous binary tested against current schema | Allowed |
| Additive schema change and previous binary tested against current schema | Allowed |
| Previous binary has exact compatibility with an older schema | Prohibited |
| Destructive, renaming, type-changing, or contract migration | Prohibited; fix forward or use a separately approved recovery |
| Older migrator would run against a newer schema | Prohibited; use a service-only rollback or fix forward |
| Data loss or corruption | Not an application rollback; restore the database to a new cluster |

Application rollback and database recovery are different operations:

- **Application rollback** restores application code and configuration. It does
  not restore database data or schema.
- **Database recovery** restores data to a new database cluster and requires an
  explicit re-pointing procedure.
- App Platform deployment rollback restores application configuration; it does
  not reverse database migrations.

A full deployment rollback must account for whether the previous deployment's
pre-deploy migration job will run. If that job contains an older migrator that
cannot validate the current schema, it will fail closed. Prefer a service-only
rollback that keeps the current migrator, or fix forward.

## Release sequence example

Current state: application A has schema 17.

1. Deploy A′. A′ is built with `LatestSchemaVersion=17` and compatibility
   `17..18`, and has been tested against both schemas.
2. Deploy B. B contains migration 18, and its pre-deploy job applies migration
   18. The database ledger becomes 1–18.
3. Verify B's health, readiness, API behavior, queue processing, and schema
   ledger.
4. If B fails and A′ was tested against schema 18, roll back the application to
   A′ without running an old migrator. The database remains at 18.
5. If A′ was not tested against schema 18, application rollback is prohibited.
   Fix forward with a new binary/migration or restore a compatible backup to a
   new cluster and re-point Atlas.

The repository includes a binary-level integration test that builds an actual
A′ binary with migrations through 17 and an actual B binary with a test-only
additive migration 18. It verifies that B creates the migration-18 probe table
and records version 18, starts A′ against the changed schema, and serves
`/healthz`, `/readyz`, and an unauthenticated-route rejection. It also proves
A′'s migrator refuses schema 18 without changing the ledger and that B's migrator
is a no-op on the already-migrated schema.

## Operational rules

- Run `atlas migrate` before the application service in a deployment.
- Verify the migration job's exit status and logs.
- Take and verify a recoverable backup before high-lock or incompatible
  migrations.
- Keep the previous compatible image digest available.
- Record the tested schema range for every release.
- Do not run production down migrations.
- Do not use a newer schema as a reason to grant runtime DDL, ownership, or
  superuser privileges.
