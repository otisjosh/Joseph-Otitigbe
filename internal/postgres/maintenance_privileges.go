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

func revokeUnrelatedMaintenanceGrants(ctx context.Context, tx pgx.Tx, schemaName, ident string) error {
	rows, err := tx.Query(ctx, `SELECT c.relname, c.relkind::text
FROM pg_class c
JOIN pg_namespace n ON n.oid = c.relnamespace
WHERE n.nspname = $1 AND c.relkind IN ('r', 'S')
ORDER BY c.relname`, schemaName)
	if err != nil {
		return fmt.Errorf("inspect maintenance grant targets: %w", err)
	}
	type grantTarget struct {
		name string
		kind string
	}
	var targets []grantTarget
	for rows.Next() {
		var target grantTarget
		if err := rows.Scan(&target.name, &target.kind); err != nil {
			rows.Close()
			return fmt.Errorf("scan maintenance grant target: %w", err)
		}
		targets = append(targets, target)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return fmt.Errorf("inspect maintenance grant targets: %w", err)
	}
	rows.Close()
	for _, target := range targets {
		if target.name == "atlas_webhook_deliveries" || target.name == "atlas_schema_migrations" {
			continue
		}
		objectType := "TABLE"
		if target.kind == "S" {
			objectType = "SEQUENCE"
		}
		if _, err := tx.Exec(ctx, `REVOKE ALL PRIVILEGES ON `+objectType+` `+qualifiedRelation(schemaName, target.name)+` FROM `+ident); err != nil {
			return fmt.Errorf("revoke unrelated maintenance privilege: %w", err)
		}
	}
	return nil
}

// VerifyMaintenancePrivileges verifies the exact least-privilege identity used
// by the webhook-retention command. It rejects runtime, migration, and
// administrative roles, memberships, schema/DDL authority, and access to any
// table other than the delivery table and migration ledger.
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
WHERE n.nspname = current_schema()
  AND c.relkind IN ('r', 'S')
  AND pg_get_userbyid(c.relowner) = current_user`).Scan(&ownedObjects); err != nil {
		return fmt.Errorf("inspect maintenance object ownership: %w", err)
	}
	if ownedObjects != 0 {
		return fmt.Errorf("%w: role owns application tables or sequences", ErrMaintenancePrivilegesExcessive)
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

	rows, err := queryer.Query(ctx, `SELECT c.relname
FROM pg_class c
JOIN pg_namespace n ON n.oid = c.relnamespace
WHERE n.nspname = current_schema() AND c.relkind = 'r'
ORDER BY c.relname`)
	if err != nil {
		return fmt.Errorf("inspect maintenance tables: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return fmt.Errorf("scan maintenance table: %w", err)
		}
		if name == "atlas_webhook_deliveries" || name == "atlas_schema_migrations" {
			continue
		}
		relation := qualifiedRelation(schemaName, name)
		for _, privilege := range []string{"SELECT", "INSERT", "UPDATE", "DELETE", "TRUNCATE", "REFERENCES", "TRIGGER"} {
			allowed, err := tablePrivilege(ctx, queryer, relation, privilege)
			if err != nil {
				return err
			}
			if allowed {
				return fmt.Errorf("%w: unexpected %s on table %s", ErrMaintenancePrivilegesExcessive, privilege, name)
			}
		}
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("inspect maintenance tables: %w", err)
	}

	rows, err = queryer.Query(ctx, `SELECT c.relname
FROM pg_class c
JOIN pg_namespace n ON n.oid = c.relnamespace
WHERE n.nspname = current_schema() AND c.relkind = 'S'
ORDER BY c.relname`)
	if err != nil {
		return fmt.Errorf("inspect maintenance sequences: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return fmt.Errorf("scan maintenance sequence: %w", err)
		}
		relation := qualifiedRelation(schemaName, name)
		for _, privilege := range []string{"USAGE", "SELECT", "UPDATE"} {
			allowed, err := sequencePrivilege(ctx, queryer, relation, privilege)
			if err != nil {
				return err
			}
			if allowed {
				return fmt.Errorf("%w: unexpected %s on sequence %s", ErrMaintenancePrivilegesExcessive, privilege, name)
			}
		}
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("inspect maintenance sequences: %w", err)
	}
	return nil
}
