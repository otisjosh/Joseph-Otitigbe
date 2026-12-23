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
	ErrRuntimePrivilegesInsufficient   = errors.New("runtime database privileges are insufficient")
	ErrRuntimePrivilegesExcessive      = errors.New("runtime database privileges are excessive")
	ErrMigrationPrivilegesInsufficient = errors.New("migration database privileges are insufficient")
)

type RuntimePrivilegeOptions struct {
	Role          string
	Database      string
	MigrationRole string
	BootstrapRole string
}

type MigrationPrivilegeOptions struct {
	Role     string
	Database string
}

type runtimeTablePrivilege struct {
	name       string
	selectPriv bool
	insert     bool
	update     bool
	delete     bool
}

// This manifest is the source of truth for runtime table access. Future
// migrations must grant exactly these privileges on their new tables.
var runtimeTablePrivileges = []runtimeTablePrivilege{
	{name: "atlas_records", selectPriv: true, insert: true, update: true, delete: true},
	{name: "atlas_roles", selectPriv: true},
	{name: "atlas_api_keys", selectPriv: true, insert: true, update: true},
	{name: "atlas_audit_events", selectPriv: true, insert: true},
	{name: "atlas_webhook_endpoints", selectPriv: true, insert: true, update: true},
	{name: "atlas_webhook_deliveries", selectPriv: true, insert: true, update: true},
	{name: "atlas_idempotency_keys", selectPriv: true, insert: true, update: true, delete: true},
	{name: "atlas_schema_migrations", selectPriv: true},
}

func applicationTableNames() []string {
	names := make([]string, 0, len(runtimeTablePrivileges))
	for _, privilege := range runtimeTablePrivileges {
		names = append(names, privilege.name)
	}
	return names
}

func VerifyRuntimePrivileges(ctx context.Context, pool *pgxpool.Pool, options RuntimePrivilegeOptions) error {
	if pool == nil {
		return errors.New("database pool is required")
	}
	if strings.TrimSpace(options.Role) == "" || strings.TrimSpace(options.Database) == "" {
		return errors.New("runtime role and database name are required")
	}
	return verifyRuntimePrivileges(ctx, pool, options)
}

func verifyRuntimePrivileges(ctx context.Context, queryer schemaQueryer, options RuntimePrivilegeOptions) error {
	var currentUser, sessionUser, currentDatabase string
	if err := queryer.QueryRow(ctx, `SELECT current_user, session_user, current_database()`).Scan(&currentUser, &sessionUser, &currentDatabase); err != nil {
		return fmt.Errorf("inspect database identity: %w", err)
	}
	if currentUser != options.Role {
		return fmt.Errorf("%w: current_user %q does not match %q", ErrRuntimePrivilegesInsufficient, currentUser, options.Role)
	}
	if sessionUser != currentUser {
		return fmt.Errorf("%w: session_user %q differs from current_user %q", ErrRuntimePrivilegesExcessive, sessionUser, currentUser)
	}
	if currentDatabase != options.Database {
		return fmt.Errorf("%w: current_database %q does not match %q", ErrRuntimePrivilegesInsufficient, currentDatabase, options.Database)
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
		return fmt.Errorf("inspect runtime role attributes: %w", err)
	}
	if superuser || createRole || createDB || replication || bypassRLS {
		return fmt.Errorf("%w: role has administrative attributes", ErrRuntimePrivilegesExcessive)
	}
	if inherit {
		return fmt.Errorf("%w: role has INHERIT enabled", ErrRuntimePrivilegesExcessive)
	}

	var memberships int
	if err := queryer.QueryRow(ctx, `SELECT count(*)
		FROM pg_auth_members m
		JOIN pg_roles member ON member.oid = m.member
		WHERE member.rolname = current_user`).Scan(&memberships); err != nil {
		return fmt.Errorf("inspect runtime role memberships: %w", err)
	}
	if memberships != 0 {
		return fmt.Errorf("%w: role has role memberships", ErrRuntimePrivilegesExcessive)
	}
	for _, role := range []string{options.MigrationRole, options.BootstrapRole} {
		if strings.TrimSpace(role) == "" {
			continue
		}
		exists, err := roleExists(ctx, queryer, role)
		if err != nil {
			return err
		}
		if !exists {
			return fmt.Errorf("%w: role %q does not exist", ErrRuntimePrivilegesInsufficient, role)
		}
		var member bool
		if err := queryer.QueryRow(ctx, `SELECT pg_has_role(current_user, $1, 'MEMBER')`, role).Scan(&member); err != nil {
			return fmt.Errorf("inspect runtime membership in %q: %w", role, err)
		}
		if member {
			return fmt.Errorf("%w: role is a member of %q", ErrRuntimePrivilegesExcessive, role)
		}
	}

	if err := requirePrivilege(ctx, queryer, `SELECT has_schema_privilege(current_user, current_schema(), 'USAGE')`, true, ErrRuntimePrivilegesInsufficient, "schema USAGE"); err != nil {
		return err
	}
	if err := requirePrivilege(ctx, queryer, `SELECT has_schema_privilege(current_user, current_schema(), 'CREATE')`, false, ErrRuntimePrivilegesExcessive, "schema CREATE"); err != nil {
		return err
	}
	if err := requirePrivilege(ctx, queryer, `SELECT has_database_privilege(current_user, current_database(), 'CONNECT')`, true, ErrRuntimePrivilegesInsufficient, "database CONNECT"); err != nil {
		return err
	}
	if err := requirePrivilege(ctx, queryer, `SELECT has_database_privilege(current_user, current_database(), 'CREATE')`, false, ErrRuntimePrivilegesExcessive, "database CREATE"); err != nil {
		return err
	}
	if err := requirePrivilege(ctx, queryer, `SELECT has_database_privilege(current_user, current_database(), 'TEMP')`, false, ErrRuntimePrivilegesExcessive, "database TEMPORARY"); err != nil {
		return err
	}

	var ownedObjects int
	if err := queryer.QueryRow(ctx, `SELECT count(*)
		FROM pg_class c
		JOIN pg_namespace n ON n.oid = c.relnamespace
		WHERE n.nspname = current_schema()
		  AND c.relkind IN ('r', 'S')
		  AND pg_get_userbyid(c.relowner) = current_user`).Scan(&ownedObjects); err != nil {
		return fmt.Errorf("inspect runtime object ownership: %w", err)
	}
	if ownedObjects != 0 {
		return fmt.Errorf("%w: role owns application tables or sequences", ErrRuntimePrivilegesExcessive)
	}
	var schemaOwner, databaseOwner string
	if err := queryer.QueryRow(ctx, `SELECT pg_get_userbyid(nspowner) FROM pg_namespace WHERE nspname = current_schema()`).Scan(&schemaOwner); err != nil {
		return fmt.Errorf("inspect public schema owner: %w", err)
	}
	if schemaOwner == currentUser {
		return fmt.Errorf("%w: role owns the public schema", ErrRuntimePrivilegesExcessive)
	}
	if err := queryer.QueryRow(ctx, `SELECT pg_get_userbyid(datdba) FROM pg_database WHERE datname = current_database()`).Scan(&databaseOwner); err != nil {
		return fmt.Errorf("inspect database owner: %w", err)
	}
	if databaseOwner == currentUser {
		return fmt.Errorf("%w: role owns the database", ErrRuntimePrivilegesExcessive)
	}

	expectedTables := make(map[string]struct{}, len(runtimeTablePrivileges))
	for _, privilege := range runtimeTablePrivileges {
		expectedTables[privilege.name] = struct{}{}
		if err := verifyRuntimeTable(ctx, queryer, schemaName, privilege); err != nil {
			return err
		}
	}
	rows, err := queryer.Query(ctx, `SELECT c.relname
		FROM pg_class c
		JOIN pg_namespace n ON n.oid = c.relnamespace
		WHERE n.nspname = current_schema() AND c.relkind = 'r'
		ORDER BY c.relname`)
	if err != nil {
		return fmt.Errorf("inspect public tables: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return fmt.Errorf("scan public table: %w", err)
		}
		if _, ok := expectedTables[name]; ok {
			continue
		}
		relation := qualifiedRelation(schemaName, name)
		for _, privilege := range []string{"SELECT", "INSERT", "UPDATE", "DELETE", "TRUNCATE", "REFERENCES", "TRIGGER"} {
			allowed, err := tablePrivilege(ctx, queryer, relation, privilege)
			if err != nil {
				return err
			}
			if allowed {
				return fmt.Errorf("%w: unexpected %s on table %s", ErrRuntimePrivilegesExcessive, privilege, name)
			}
		}
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("inspect public tables: %w", err)
	}

	expectedSequences, err := applicationSequences(ctx, queryer, schemaName, applicationTableNames())
	if err != nil {
		return err
	}
	expectedSequenceSet := make(map[string]struct{}, len(expectedSequences))
	for _, sequence := range expectedSequences {
		expectedSequenceSet[sequence] = struct{}{}
		relation := qualifiedRelation(schemaName, sequence)
		for _, check := range []struct {
			privilege string
			want      bool
			kind      error
		}{
			{"USAGE", true, ErrRuntimePrivilegesInsufficient},
			{"SELECT", false, ErrRuntimePrivilegesExcessive},
			{"UPDATE", false, ErrRuntimePrivilegesExcessive},
		} {
			allowed, err := sequencePrivilege(ctx, queryer, relation, check.privilege)
			if err != nil {
				return err
			}
			if allowed != check.want {
				return fmt.Errorf("%w: sequence %s %s = %t", check.kind, sequence, check.privilege, allowed)
			}
		}
	}
	rows, err = queryer.Query(ctx, `SELECT c.relname
		FROM pg_class c
		JOIN pg_namespace n ON n.oid = c.relnamespace
		WHERE n.nspname = current_schema() AND c.relkind = 'S'
		ORDER BY c.relname`)
	if err != nil {
		return fmt.Errorf("inspect public sequences: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return fmt.Errorf("scan public sequence: %w", err)
		}
		if _, ok := expectedSequenceSet[name]; ok {
			continue
		}
		relation := qualifiedRelation(schemaName, name)
		for _, privilege := range []string{"USAGE", "SELECT", "UPDATE"} {
			allowed, err := sequencePrivilege(ctx, queryer, relation, privilege)
			if err != nil {
				return err
			}
			if allowed {
				return fmt.Errorf("%w: unexpected %s on sequence %s", ErrRuntimePrivilegesExcessive, privilege, name)
			}
		}
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("inspect public sequences: %w", err)
	}

	for _, function := range []string{
		"pg_catalog.pg_advisory_xact_lock(bigint)",
		"pg_catalog.pg_try_advisory_xact_lock(bigint)",
	} {
		var allowed bool
		if err := queryer.QueryRow(ctx, `SELECT has_function_privilege(current_user, $1, 'EXECUTE')`, function).Scan(&allowed); err != nil {
			return fmt.Errorf("inspect runtime function privilege: %w", err)
		}
		if !allowed {
			return fmt.Errorf("%w: missing EXECUTE on %s", ErrRuntimePrivilegesInsufficient, function)
		}
	}
	return nil
}

func verifyRuntimeTable(ctx context.Context, queryer schemaQueryer, schemaName string, expected runtimeTablePrivilege) error {
	relation := qualifiedRelation(schemaName, expected.name)
	for _, check := range []struct {
		privilege string
		want      bool
		kind      error
	}{
		{"SELECT", expected.selectPriv, ErrRuntimePrivilegesInsufficient},
		{"INSERT", expected.insert, ErrRuntimePrivilegesInsufficient},
		{"UPDATE", expected.update, ErrRuntimePrivilegesInsufficient},
		{"DELETE", expected.delete, ErrRuntimePrivilegesInsufficient},
		{"TRUNCATE", false, ErrRuntimePrivilegesExcessive},
		{"REFERENCES", false, ErrRuntimePrivilegesExcessive},
		{"TRIGGER", false, ErrRuntimePrivilegesExcessive},
	} {
		allowed, err := tablePrivilege(ctx, queryer, relation, check.privilege)
		if err != nil {
			return err
		}
		if allowed != check.want {
			if check.want {
				return fmt.Errorf("%w: table %s is missing %s", ErrRuntimePrivilegesInsufficient, expected.name, check.privilege)
			}
			return fmt.Errorf("%w: table %s has unexpected %s", ErrRuntimePrivilegesExcessive, expected.name, check.privilege)
		}
	}
	return nil
}

func VerifyMigrationPrivileges(ctx context.Context, pool *pgxpool.Pool, options MigrationPrivilegeOptions) error {
	if pool == nil {
		return errors.New("database pool is required")
	}
	if strings.TrimSpace(options.Role) == "" || strings.TrimSpace(options.Database) == "" {
		return errors.New("migration role and database name are required")
	}
	return verifyMigrationPrivileges(ctx, pool, options)
}

func verifyMigrationPrivileges(ctx context.Context, queryer schemaQueryer, options MigrationPrivilegeOptions) error {
	var currentUser, sessionUser, currentDatabase string
	if err := queryer.QueryRow(ctx, `SELECT current_user, session_user, current_database()`).Scan(&currentUser, &sessionUser, &currentDatabase); err != nil {
		return fmt.Errorf("inspect migration database identity: %w", err)
	}
	if currentUser != options.Role {
		return fmt.Errorf("%w: current_user %q does not match %q", ErrMigrationPrivilegesInsufficient, currentUser, options.Role)
	}
	if sessionUser != currentUser {
		return fmt.Errorf("%w: session_user %q differs from current_user %q", ErrMigrationPrivilegesInsufficient, sessionUser, currentUser)
	}
	if currentDatabase != options.Database {
		return fmt.Errorf("%w: current_database %q does not match %q", ErrMigrationPrivilegesInsufficient, currentDatabase, options.Database)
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
		return fmt.Errorf("inspect migration role attributes: %w", err)
	}
	if superuser || createRole || createDB || replication || bypassRLS {
		return fmt.Errorf("%w: migration role has administrative attributes", ErrMigrationPrivilegesInsufficient)
	}
	if inherit {
		return fmt.Errorf("%w: migration role has INHERIT enabled", ErrMigrationPrivilegesInsufficient)
	}
	rows, err := queryer.Query(ctx, `SELECT target.rolname
		FROM pg_auth_members m
		JOIN pg_roles member ON member.oid = m.member
		JOIN pg_roles target ON target.oid = m.roleid
		WHERE member.rolname = current_user
		ORDER BY target.rolname`)
	if err != nil {
		return fmt.Errorf("inspect migration role memberships: %w", err)
	}
	defer rows.Close()
	var memberships []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return fmt.Errorf("scan migration role membership: %w", err)
		}
		memberships = append(memberships, name)
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("inspect migration role memberships: %w", err)
	}
	if len(memberships) != 0 {
		return fmt.Errorf("%w: migration role has memberships in %s", ErrMigrationPrivilegesInsufficient, strings.Join(memberships, ", "))
	}
	if err := requirePrivilege(ctx, queryer, `SELECT has_database_privilege(current_user, current_database(), 'CONNECT')`, true, ErrMigrationPrivilegesInsufficient, "database CONNECT"); err != nil {
		return err
	}
	if err := requirePrivilege(ctx, queryer, `SELECT has_schema_privilege(current_user, current_schema(), 'USAGE')`, true, ErrMigrationPrivilegesInsufficient, "schema USAGE"); err != nil {
		return err
	}
	if err := requirePrivilege(ctx, queryer, `SELECT has_schema_privilege(current_user, current_schema(), 'CREATE')`, true, ErrMigrationPrivilegesInsufficient, "schema CREATE"); err != nil {
		return err
	}

	tables, err := relationOwners(ctx, queryer, schemaName, "r", applicationTableNames())
	if err != nil {
		return err
	}
	for _, relation := range tables {
		if relation.owner != currentUser {
			return fmt.Errorf("%w: table %s is owned by %s", ErrMigrationPrivilegesInsufficient, relation.name, relation.owner)
		}
	}
	sequences, err := applicationSequences(ctx, queryer, schemaName, applicationTableNames())
	if err != nil {
		return err
	}
	sequenceOwners, err := relationOwners(ctx, queryer, schemaName, "S", sequences)
	if err != nil {
		return err
	}
	for _, relation := range sequenceOwners {
		if relation.owner != currentUser {
			return fmt.Errorf("%w: sequence %s is owned by %s", ErrMigrationPrivilegesInsufficient, relation.name, relation.owner)
		}
	}
	return nil
}

// ReconcileRuntimePrivileges applies the explicit runtime ACL matrix to
// existing objects. It never changes schema versions or migration history.
func ReconcileRuntimePrivileges(ctx context.Context, pool *pgxpool.Pool, runtimeRole string) error {
	if pool == nil {
		return errors.New("database pool is required")
	}
	if strings.TrimSpace(runtimeRole) == "" {
		return errors.New("runtime role is required")
	}
	exists, err := roleExists(ctx, pool, runtimeRole)
	if err != nil {
		return err
	}
	if !exists {
		return fmt.Errorf("%w: runtime role %q does not exist", ErrRuntimePrivilegesInsufficient, runtimeRole)
	}

	tx, err := pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("begin runtime ACL transaction: %w", err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()

	schemaName, err := currentSchema(ctx, tx)
	if err != nil {
		return err
	}
	runtimeIdent := quoteIdentifier(runtimeRole)
	for _, expected := range runtimeTablePrivileges {
		relation := qualifiedRelation(schemaName, expected.name)
		if _, err := tx.Exec(ctx, `REVOKE ALL PRIVILEGES ON TABLE `+relation+` FROM PUBLIC`); err != nil {
			return fmt.Errorf("revoke PUBLIC privileges on %s: %w", expected.name, err)
		}
		if _, err := tx.Exec(ctx, `REVOKE ALL PRIVILEGES ON TABLE `+relation+` FROM `+runtimeIdent); err != nil {
			return fmt.Errorf("revoke runtime privileges on %s: %w", expected.name, err)
		}
		privileges := make([]string, 0, 4)
		if expected.selectPriv {
			privileges = append(privileges, "SELECT")
		}
		if expected.insert {
			privileges = append(privileges, "INSERT")
		}
		if expected.update {
			privileges = append(privileges, "UPDATE")
		}
		if expected.delete {
			privileges = append(privileges, "DELETE")
		}
		if _, err := tx.Exec(ctx, `GRANT `+strings.Join(privileges, ", ")+` ON TABLE `+relation+` TO `+runtimeIdent); err != nil {
			return fmt.Errorf("grant runtime privileges on %s: %w", expected.name, err)
		}
	}

	sequences, err := applicationSequences(ctx, tx, schemaName, applicationTableNames())
	if err != nil {
		return err
	}
	for _, sequence := range sequences {
		relation := qualifiedRelation(schemaName, sequence)
		if _, err := tx.Exec(ctx, `REVOKE ALL PRIVILEGES ON SEQUENCE `+relation+` FROM PUBLIC`); err != nil {
			return fmt.Errorf("revoke PUBLIC privileges on sequence %s: %w", sequence, err)
		}
		if _, err := tx.Exec(ctx, `REVOKE ALL PRIVILEGES ON SEQUENCE `+relation+` FROM `+runtimeIdent); err != nil {
			return fmt.Errorf("revoke runtime privileges on sequence %s: %w", sequence, err)
		}
		if _, err := tx.Exec(ctx, `GRANT USAGE ON SEQUENCE `+relation+` TO `+runtimeIdent); err != nil {
			return fmt.Errorf("grant runtime USAGE on sequence %s: %w", sequence, err)
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("commit runtime ACL transaction: %w", err)
	}
	return nil
}

func requirePrivilege(ctx context.Context, queryer schemaQueryer, query string, want bool, kind error, label string) error {
	var allowed bool
	if err := queryer.QueryRow(ctx, query).Scan(&allowed); err != nil {
		return fmt.Errorf("inspect %s privilege: %w", label, err)
	}
	if allowed != want {
		return fmt.Errorf("%w: %s = %t", kind, label, allowed)
	}
	return nil
}

func tablePrivilege(ctx context.Context, queryer schemaQueryer, relation, privilege string) (bool, error) {
	var allowed bool
	if err := queryer.QueryRow(ctx, `SELECT has_table_privilege(current_user, $1, $2)`, relation, privilege).Scan(&allowed); err != nil {
		return false, fmt.Errorf("inspect table privilege %s: %w", privilege, err)
	}
	return allowed, nil
}

func sequencePrivilege(ctx context.Context, queryer schemaQueryer, relation, privilege string) (bool, error) {
	var allowed bool
	if err := queryer.QueryRow(ctx, `SELECT has_sequence_privilege(current_user, $1, $2)`, relation, privilege).Scan(&allowed); err != nil {
		return false, fmt.Errorf("inspect sequence privilege %s: %w", privilege, err)
	}
	return allowed, nil
}

func applicationSequences(ctx context.Context, queryer schemaQueryer, schemaName string, tables []string) ([]string, error) {
	rows, err := queryer.Query(ctx, `SELECT DISTINCT seq.relname
		FROM pg_class seq
		JOIN pg_namespace sn ON sn.oid = seq.relnamespace
		JOIN pg_depend dep ON dep.objid = seq.oid
		JOIN pg_class tbl ON tbl.oid = dep.refobjid
		JOIN pg_namespace tn ON tn.oid = tbl.relnamespace
		WHERE sn.nspname = $1
		  AND tn.nspname = $1
		  AND seq.relkind = 'S'
		  AND tbl.relkind = 'r'
		  AND dep.classid = 'pg_class'::regclass
		  AND dep.refclassid = 'pg_class'::regclass
		  AND dep.deptype IN ('a', 'i')
		  AND tbl.relname = ANY($2)
		ORDER BY seq.relname`, schemaName, tables)
	if err != nil {
		return nil, fmt.Errorf("discover application sequences: %w", err)
	}
	defer rows.Close()
	sequences := make([]string, 0)
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return nil, fmt.Errorf("scan application sequence: %w", err)
		}
		sequences = append(sequences, name)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("discover application sequences: %w", err)
	}
	return sequences, nil
}

func roleExists(ctx context.Context, queryer schemaQueryer, role string) (bool, error) {
	var exists bool
	if err := queryer.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = $1)`, role).Scan(&exists); err != nil {
		return false, fmt.Errorf("inspect role %q: %w", role, err)
	}
	return exists, nil
}

func currentSchema(ctx context.Context, queryer schemaQueryer) (string, error) {
	var schema string
	if err := queryer.QueryRow(ctx, `SELECT COALESCE(current_schema(), 'public')`).Scan(&schema); err != nil {
		return "", fmt.Errorf("inspect current schema: %w", err)
	}
	return schema, nil
}

func qualifiedRelation(schema, name string) string {
	return pgx.Identifier{schema, name}.Sanitize()
}

func quoteIdentifier(name string) string {
	return pgx.Identifier{name}.Sanitize()
}

func IsPrivilegeError(err error) bool {
	return errors.Is(err, ErrRuntimePrivilegesInsufficient) ||
		errors.Is(err, ErrRuntimePrivilegesExcessive) ||
		errors.Is(err, ErrMigrationPrivilegesInsufficient) ||
		errors.Is(err, ErrMaintenancePrivilegesInsufficient) ||
		errors.Is(err, ErrMaintenancePrivilegesExcessive)
}
