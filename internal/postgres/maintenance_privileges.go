package postgres

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

var (
	ErrMaintenancePrivilegesInsufficient = errors.New("maintenance database privileges are insufficient")
	ErrMaintenancePrivilegesExcessive    = errors.New("maintenance database privileges are excessive")
)

type MaintenancePrivilegeOptions struct {
	Role     string
	Database string
}

// RoleExists reports whether a PostgreSQL role exists.
func RoleExists(ctx context.Context, pool *pgxpool.Pool, role string) (bool, error) {
	if pool == nil {
		return false, errors.New("database pool is required")
	}
	if err := ValidateRoleName(role); err != nil {
		return false, err
	}
	return roleExists(ctx, pool, role)
}

// ReconcileMaintenancePrivileges applies the explicit ACL required by the
// webhook-retention command. It grants only delivery-table SELECT/DELETE and
// migration-ledger SELECT; it never grants runtime or migration privileges.
func ReconcileMaintenancePrivileges(ctx context.Context, pool *pgxpool.Pool, role string) error {
	if pool == nil {
		return errors.New("database pool is required")
	}
	if err := ValidateRoleName(role); err != nil {
		return err
	}
	exists, err := roleExists(ctx, pool, role)
	if err != nil {
		return err
	}
	if !exists {
		return fmt.Errorf("%w: maintenance role %q does not exist", ErrMaintenancePrivilegesInsufficient, role)
	}

	tx, err := pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("begin maintenance ACL transaction: %w", err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()

	schemaName, err := currentSchema(ctx, tx)
	if err != nil {
		return err
	}
	if err := grantMaintenanceTablePrivileges(ctx, tx, schemaName, role); err != nil {
		return err
	}
	deliveries := qualifiedRelation(schemaName, "atlas_webhook_deliveries")
	ledger := qualifiedRelation(schemaName, "atlas_schema_migrations")
	var ready bool
	if err := tx.QueryRow(ctx, `SELECT to_regclass($1) IS NOT NULL AND to_regclass($2) IS NOT NULL`, deliveries, ledger).Scan(&ready); err != nil {
		return fmt.Errorf("inspect maintenance tables: %w", err)
	}
	if !ready {
		return errors.New("webhook retention tables are not initialized")
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("commit maintenance ACL transaction: %w", err)
	}
	return nil
}

func grantMaintenanceTablePrivileges(ctx context.Context, tx pgx.Tx, schemaName, role string) error {
	deliveries := qualifiedRelation(schemaName, "atlas_webhook_deliveries")
	ledger := qualifiedRelation(schemaName, "atlas_schema_migrations")
	var deliveriesExists, ledgerExists bool
	if err := tx.QueryRow(ctx, `SELECT to_regclass($1) IS NOT NULL, to_regclass($2) IS NOT NULL`, deliveries, ledger).Scan(&deliveriesExists, &ledgerExists); err != nil {
		return fmt.Errorf("inspect maintenance tables: %w", err)
	}
	ident := quoteIdentifier(role)
	if deliveriesExists {
		for _, statement := range []string{
			`REVOKE ALL PRIVILEGES ON TABLE ` + deliveries + ` FROM PUBLIC`,
			`REVOKE ALL PRIVILEGES ON TABLE ` + deliveries + ` FROM ` + ident,
			`GRANT SELECT, DELETE ON TABLE ` + deliveries + ` TO ` + ident,
		} {
			if _, err := tx.Exec(ctx, statement); err != nil {
				return fmt.Errorf("apply maintenance delivery privilege: %w", err)
			}
		}
	}
	if ledgerExists {
		for _, statement := range []string{
			`REVOKE ALL PRIVILEGES ON TABLE ` + ledger + ` FROM PUBLIC`,
			`REVOKE ALL PRIVILEGES ON TABLE ` + ledger + ` FROM ` + ident,
			`GRANT SELECT ON TABLE ` + ledger + ` TO ` + ident,
		} {
			if _, err := tx.Exec(ctx, statement); err != nil {
				return fmt.Errorf("apply maintenance ledger privilege: %w", err)
			}
		}
	}
	if err := revokeUnrelatedMaintenanceGrants(ctx, tx, schemaName, ident); err != nil {
		return err
	}
	return nil
}

// Operator-created relations are outside the migration role's authority and must not
// block a reconcile; verification still rejects any maintenance grant on them.
func revokeUnrelatedMaintenanceGrants(ctx context.Context, tx pgx.Tx, schemaName, ident string) error {
	for _, name := range applicationTableNames() {
		if name == "atlas_webhook_deliveries" || name == "atlas_schema_migrations" {
			continue
		}
		if _, err := tx.Exec(ctx, `REVOKE ALL PRIVILEGES ON TABLE `+qualifiedRelation(schemaName, name)+` FROM `+ident); err != nil {
			return fmt.Errorf("revoke unrelated maintenance table privilege: %w", err)
		}
	}
	sequences, err := applicationSequences(ctx, tx, schemaName, applicationTableNames())
	if err != nil {
		return err
	}
	for _, name := range sequences {
		if _, err := tx.Exec(ctx, `REVOKE ALL PRIVILEGES ON SEQUENCE `+qualifiedRelation(schemaName, name)+` FROM `+ident); err != nil {
			return fmt.Errorf("revoke unrelated maintenance sequence privilege: %w", err)
		}
	}
	return nil
}

type maintenanceRelationKey struct {
	schema string
	name   string
}

// verifyMaintenanceRelationPrivileges inspects explicit ACL entries on every
// relation in every non-system schema. It deliberately reads catalog ACLs
// rather than a fixed list of privileges so views, partitioned tables,
// materialized views, foreign tables, sequences, and future relation kinds are
// all covered.
func verifyMaintenanceRelationPrivileges(ctx context.Context, queryer schemaQueryer, schemaName string) error {
	expected := map[maintenanceRelationKey]map[string]bool{
		{schemaName, "atlas_webhook_deliveries"}: {"SELECT": true, "DELETE": true},
		{schemaName, "atlas_schema_migrations"}:  {"SELECT": true},
	}
	granted := make(map[maintenanceRelationKey]map[string]bool)
	rows, err := queryer.Query(ctx, `SELECT n.nspname, c.relname, acl.privilege_type, acl.is_grantable,
		CASE WHEN acl.grantee = 0 THEN 'PUBLIC' ELSE pg_get_userbyid(acl.grantee) END
FROM pg_class c
JOIN pg_namespace n ON n.oid = c.relnamespace
CROSS JOIN LATERAL aclexplode(c.relacl) acl
WHERE n.nspname NOT IN ('pg_catalog', 'information_schema', 'pg_toast')
  AND n.nspname NOT LIKE 'pg_temp_%' AND n.nspname NOT LIKE 'pg_toast_temp_%'
  AND acl.grantee IN (0, (SELECT oid FROM pg_roles WHERE rolname = current_user))
ORDER BY n.nspname, c.relname, acl.privilege_type, acl.grantee`)
	if err != nil {
		return fmt.Errorf("inspect maintenance relation privileges: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var schema, relation, privilege, grantee string
		var grantable bool
		if err := rows.Scan(&schema, &relation, &privilege, &grantable, &grantee); err != nil {
			return fmt.Errorf("scan maintenance relation privilege: %w", err)
		}
		key := maintenanceRelationKey{schema: schema, name: relation}
		if grantee == "PUBLIC" {
			return fmt.Errorf("%w: unexpected PUBLIC %s privilege on %s", ErrMaintenancePrivilegesExcessive, privilege, qualifiedRelation(schema, relation))
		}
		allowed, ok := expected[key]
		if !ok {
			return fmt.Errorf("%w: unexpected %s privilege on %s", ErrMaintenancePrivilegesExcessive, privilege, qualifiedRelation(schema, relation))
		}
		if !allowed[privilege] {
			return fmt.Errorf("%w: unexpected %s privilege on %s", ErrMaintenancePrivilegesExcessive, privilege, qualifiedRelation(schema, relation))
		}
		if grantable {
			return fmt.Errorf("%w: unexpected grant option on %s", ErrMaintenancePrivilegesExcessive, qualifiedRelation(schema, relation))
		}
		if granted[key] == nil {
			granted[key] = make(map[string]bool)
		}
		granted[key][privilege] = true
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("inspect maintenance relation privileges: %w", err)
	}
	for key, privileges := range expected {
		for privilege := range privileges {
			if !granted[key][privilege] {
				return fmt.Errorf("%w: missing %s on %s", ErrMaintenancePrivilegesInsufficient, privilege, qualifiedRelation(key.schema, key.name))
			}
		}
	}

	rows, err = queryer.Query(ctx, `SELECT n.nspname, c.relname, a.attname, acl.privilege_type,
		CASE WHEN acl.grantee = 0 THEN 'PUBLIC' ELSE pg_get_userbyid(acl.grantee) END
FROM pg_attribute a
JOIN pg_class c ON c.oid = a.attrelid
JOIN pg_namespace n ON n.oid = c.relnamespace
CROSS JOIN LATERAL aclexplode(a.attacl) acl
WHERE n.nspname NOT IN ('pg_catalog', 'information_schema', 'pg_toast')
  AND n.nspname NOT LIKE 'pg_temp_%' AND n.nspname NOT LIKE 'pg_toast_temp_%'
  AND a.attnum > 0 AND NOT a.attisdropped
  AND acl.grantee IN (0, (SELECT oid FROM pg_roles WHERE rolname = current_user))
ORDER BY n.nspname, c.relname, a.attname, acl.privilege_type, acl.grantee`)
	if err != nil {
		return fmt.Errorf("inspect maintenance column privileges: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var schema, relation, column, privilege, grantee string
		if err := rows.Scan(&schema, &relation, &column, &privilege, &grantee); err != nil {
			return fmt.Errorf("scan maintenance column privilege: %w", err)
		}
		return fmt.Errorf("%w: unexpected %s %s privilege on %s.%s", ErrMaintenancePrivilegesExcessive, grantee, privilege, qualifiedRelation(schema, relation), column)
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("inspect maintenance column privileges: %w", err)
	}
	return nil
}

// VerifyMaintenancePrivileges verifies the exact least-privilege identity used
// by the webhook-retention command. It rejects runtime, migration, and
// administrative roles, memberships, schema/DDL authority, and access to any
// relation or column other than the delivery table and migration ledger.
func VerifyMaintenancePrivileges(ctx context.Context, pool *pgxpool.Pool, options MaintenancePrivilegeOptions) error {
	if pool == nil {
		return errors.New("database pool is required")
	}
	if strings.TrimSpace(options.Role) == "" || strings.TrimSpace(options.Database) == "" {
		return errors.New("maintenance role and database name are required")
	}
	return verifyMaintenancePrivileges(ctx, pool, options)
}

func verifyMaintenancePrivileges(ctx context.Context, queryer schemaQueryer, options MaintenancePrivilegeOptions) error {
	var currentUser, sessionUser, currentDatabase string
	if err := queryer.QueryRow(ctx, `SELECT current_user, session_user, current_database()`).Scan(&currentUser, &sessionUser, &currentDatabase); err != nil {
		return fmt.Errorf("inspect maintenance database identity: %w", err)
	}
	if currentUser != options.Role {
		return fmt.Errorf("%w: current_user %q does not match %q", ErrMaintenancePrivilegesInsufficient, currentUser, options.Role)
	}
	if sessionUser != currentUser {
		return fmt.Errorf("%w: session_user %q differs from current_user %q", ErrMaintenancePrivilegesExcessive, sessionUser, currentUser)
	}
	if currentDatabase != options.Database {
		return fmt.Errorf("%w: current_database %q does not match %q", ErrMaintenancePrivilegesInsufficient, currentDatabase, options.Database)
	}
	schemaName, err := currentSchema(ctx, queryer)
	if err != nil {
		return err
	}

	var superuser, createRole, createDB, replication, bypassRLS, inherit bool
	if err := queryer.QueryRow(ctx, `SELECT rolsuper, rolcreaterole, rolcreatedb, rolreplication, rolbypassrls, rolinherit
FROM pg_roles WHERE rolname = current_user`).Scan(
		&superuser, &createRole, &createDB, &replication, &bypassRLS, &inherit,
	); err != nil {
		return fmt.Errorf("inspect maintenance role attributes: %w", err)
	}
	if superuser || createRole || createDB || replication || bypassRLS {
		return fmt.Errorf("%w: role has administrative attributes", ErrMaintenancePrivilegesExcessive)
	}
	if inherit {
		return fmt.Errorf("%w: role has INHERIT enabled", ErrMaintenancePrivilegesExcessive)
	}
	var memberships int
	if err := queryer.QueryRow(ctx, `SELECT count(*)
FROM pg_auth_members m
JOIN pg_roles member ON member.oid = m.member
WHERE member.rolname = current_user`).Scan(&memberships); err != nil {
		return fmt.Errorf("inspect maintenance role memberships: %w", err)
	}
	if memberships != 0 {
		return fmt.Errorf("%w: role has role memberships", ErrMaintenancePrivilegesExcessive)
	}

	if err := requirePrivilege(ctx, queryer, `SELECT has_schema_privilege(current_user, current_schema(), 'USAGE')`, true, ErrMaintenancePrivilegesInsufficient, "schema USAGE"); err != nil {
		return err
	}
	if err := requirePrivilege(ctx, queryer, `SELECT has_schema_privilege(current_user, current_schema(), 'CREATE')`, false, ErrMaintenancePrivilegesExcessive, "schema CREATE"); err != nil {
		return err
	}
	if err := requirePrivilege(ctx, queryer, `SELECT has_database_privilege(current_user, current_database(), 'CONNECT')`, true, ErrMaintenancePrivilegesInsufficient, "database CONNECT"); err != nil {
		return err
	}
	if err := requirePrivilege(ctx, queryer, `SELECT has_database_privilege(current_user, current_database(), 'CREATE')`, false, ErrMaintenancePrivilegesExcessive, "database CREATE"); err != nil {
		return err
	}
	if err := requirePrivilege(ctx, queryer, `SELECT has_database_privilege(current_user, current_database(), 'TEMP')`, false, ErrMaintenancePrivilegesExcessive, "database TEMPORARY"); err != nil {
		return err
	}

	var ownedObjects int

	if err := queryer.QueryRow(ctx, `SELECT count(*)
FROM pg_class c
JOIN pg_namespace n ON n.oid = c.relnamespace
WHERE n.nspname NOT IN ('pg_catalog', 'information_schema', 'pg_toast')
  AND n.nspname NOT LIKE 'pg_temp_%' AND n.nspname NOT LIKE 'pg_toast_temp_%'
  AND pg_get_userbyid(c.relowner) = current_user`).Scan(&ownedObjects); err != nil {
		return fmt.Errorf("inspect maintenance object ownership: %w", err)
	}
	if ownedObjects != 0 {
		return fmt.Errorf("%w: role owns relations", ErrMaintenancePrivilegesExcessive)
	}
	var ownedSchemas int
	if err := queryer.QueryRow(ctx, `SELECT count(*) FROM pg_namespace n
WHERE n.nspname NOT IN ('pg_catalog', 'information_schema', 'pg_toast')
  AND n.nspname NOT LIKE 'pg_temp_%' AND n.nspname NOT LIKE 'pg_toast_temp_%'
  AND n.nspowner = (SELECT oid FROM pg_roles WHERE rolname = current_user)`).Scan(&ownedSchemas); err != nil {
		return fmt.Errorf("inspect maintenance schema ownership: %w", err)
	}
	if ownedSchemas != 0 {
		return fmt.Errorf("%w: role owns schemas", ErrMaintenancePrivilegesExcessive)
	}
	var schemasWithCreate int
	if err := queryer.QueryRow(ctx, `SELECT count(*) FROM pg_namespace n
WHERE n.nspname NOT IN ('pg_catalog', 'information_schema', 'pg_toast')
  AND n.nspname NOT LIKE 'pg_temp_%' AND n.nspname NOT LIKE 'pg_toast_temp_%'
  AND has_schema_privilege(current_user, n.oid, 'CREATE')`).Scan(&schemasWithCreate); err != nil {
		return fmt.Errorf("inspect maintenance schema CREATE authority: %w", err)
	}
	if schemasWithCreate != 0 {
		return fmt.Errorf("%w: role has CREATE on a schema", ErrMaintenancePrivilegesExcessive)
	}
	var schemasWithUsage int
	if err := queryer.QueryRow(ctx, `SELECT count(*) FROM pg_namespace n
WHERE n.nspname NOT IN ('pg_catalog', 'information_schema', 'pg_toast')
  AND n.nspname NOT LIKE 'pg_temp_%' AND n.nspname NOT LIKE 'pg_toast_temp_%'
  AND n.nspname <> $1
  AND has_schema_privilege(current_user, n.oid, 'USAGE')`, schemaName).Scan(&schemasWithUsage); err != nil {
		return fmt.Errorf("inspect maintenance schema USAGE authority: %w", err)
	}
	if schemasWithUsage != 0 {
		return fmt.Errorf("%w: role has USAGE on a schema outside the application schema", ErrMaintenancePrivilegesExcessive)
	}
	var schemaGrantOptions int
	if err := queryer.QueryRow(ctx, `SELECT count(*)
FROM pg_namespace n
CROSS JOIN LATERAL aclexplode(n.nspacl) acl
WHERE n.nspname NOT IN ('pg_catalog', 'information_schema', 'pg_toast')
  AND n.nspname NOT LIKE 'pg_temp_%' AND n.nspname NOT LIKE 'pg_toast_temp_%'
  AND acl.grantee IN (0, (SELECT oid FROM pg_roles WHERE rolname = current_user))
  AND acl.is_grantable`).Scan(&schemaGrantOptions); err != nil {
		return fmt.Errorf("inspect maintenance schema grant options: %w", err)
	}
	if schemaGrantOptions != 0 {
		return fmt.Errorf("%w: role has a schema privilege with grant option", ErrMaintenancePrivilegesExcessive)
	}

	deliveries := qualifiedRelation(schemaName, "atlas_webhook_deliveries")
	ledger := qualifiedRelation(schemaName, "atlas_schema_migrations")
	for _, check := range []struct {
		relation  string
		privilege string
		want      bool
	}{
		{deliveries, "SELECT", true},
		{deliveries, "DELETE", true},
		{deliveries, "INSERT", false},
		{deliveries, "UPDATE", false},
		{deliveries, "TRUNCATE", false},
		{deliveries, "REFERENCES", false},
		{deliveries, "TRIGGER", false},
		{ledger, "SELECT", true},
		{ledger, "INSERT", false},
		{ledger, "UPDATE", false},
		{ledger, "DELETE", false},
		{ledger, "TRUNCATE", false},
	} {
		allowed, err := tablePrivilege(ctx, queryer, check.relation, check.privilege)
		if err != nil {
			return err
		}
		if allowed != check.want {
			if check.want {
				return fmt.Errorf("%w: missing %s on %s", ErrMaintenancePrivilegesInsufficient, check.privilege, check.relation)
			}
			return fmt.Errorf("%w: unexpected %s on %s", ErrMaintenancePrivilegesExcessive, check.privilege, check.relation)
		}
	}

	if err := verifyMaintenanceRelationPrivileges(ctx, queryer, schemaName); err != nil {
		return err
	}
	return nil
}
