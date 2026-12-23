package postgres

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

type ProvisionMode string

const (
	ProvisionFresh   ProvisionMode = "fresh"
	ProvisionUpgrade ProvisionMode = "upgrade"
)

type ProvisionOptions struct {
	Mode                ProvisionMode
	BootstrapRole       string
	MigrationRole       string
	RuntimeRole         string
	MaintenanceRole     string
	MigrationPassword   string
	RuntimePassword     string
	MaintenancePassword string
	DatabaseName        string
}

var roleNamePattern = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

func ValidateRoleName(role string) error {
	if !roleNamePattern.MatchString(role) {
		return fmt.Errorf("role name %q is not a simple PostgreSQL identifier", role)
	}
	return nil
}

func ValidateDistinctRoles(bootstrapRole, migrationRole, runtimeRole string) error {
	return ValidateProvisionRoles(bootstrapRole, migrationRole, runtimeRole, "")
}

// ValidateProvisionRoles validates every configured login role, including the
// optional maintenance role. Empty optional roles are ignored for backward
// compatibility with installations that have not yet provisioned maintenance.
func ValidateProvisionRoles(bootstrapRole, migrationRole, runtimeRole, maintenanceRole string) error {
	roles := []string{bootstrapRole, migrationRole, runtimeRole, maintenanceRole}
	for _, role := range roles {
		if role == "" {
			continue
		}
		if err := ValidateRoleName(role); err != nil {
			return err
		}
	}
	for i := 0; i < len(roles); i++ {
		if roles[i] == "" {
			continue
		}
		for j := i + 1; j < len(roles); j++ {
			if roles[i] == roles[j] {
				return errors.New("bootstrap, migration, runtime, and maintenance roles must be different")
			}
		}
	}
	return nil
}

// Provision creates the role model and, for upgrades, transfers ownership of
// existing application objects. It never resets an existing role password.
func Provision(ctx context.Context, pool *pgxpool.Pool, options ProvisionOptions) error {
	if pool == nil {
		return errors.New("database pool is required")
	}
	if options.Mode != ProvisionFresh && options.Mode != ProvisionUpgrade {
		return errors.New("provision mode must be fresh or upgrade")
	}
	if err := ValidateProvisionRoles(options.BootstrapRole, options.MigrationRole, options.RuntimeRole, options.MaintenanceRole); err != nil {
		return err
	}
	if strings.TrimSpace(options.DatabaseName) == "" {
		return errors.New("database name is required")
	}

	tx, err := pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("begin provisioning transaction: %w", err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()

	var currentUser, currentDatabase string
	if err := tx.QueryRow(ctx, `SELECT current_user, current_database()`).Scan(&currentUser, &currentDatabase); err != nil {
		return fmt.Errorf("inspect provisioning identity: %w", err)
	}
	if currentUser != options.BootstrapRole {
		return fmt.Errorf("provisioning must run as %q, not %q", options.BootstrapRole, currentUser)
	}
	if currentDatabase != options.DatabaseName {
		return fmt.Errorf("provisioning database %q does not match %q", currentDatabase, options.DatabaseName)
	}
	if err := setProvisionTimeouts(ctx, tx); err != nil {
		return err
	}

	if options.Mode == ProvisionFresh {
		hasTables, err := hasApplicationTables(ctx, tx)
		if err != nil {
			return err
		}
		if hasTables {
			return errors.New("fresh provisioning found existing application tables; use upgrade mode")
		}
	}

	if err := ensureRole(ctx, tx, options.MigrationRole, options.MigrationPassword); err != nil {
		return err
	}
	if err := ensureRole(ctx, tx, options.RuntimeRole, options.RuntimePassword); err != nil {
		return err
	}
	if options.MaintenanceRole != "" {
		if err := ensureRole(ctx, tx, options.MaintenanceRole, options.MaintenancePassword); err != nil {
			return err
		}
	}
	if err := grantDatabaseAndSchema(ctx, tx, options); err != nil {
		return err
	}
	if options.Mode == ProvisionUpgrade {
		if err := transferApplicationOwnership(ctx, tx, options.MigrationRole); err != nil {
			return err
		}
	}
	if err := cleanupMigrationMemberships(ctx, tx, options.MigrationRole, options.BootstrapRole); err != nil {
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("commit provisioning transaction: %w", err)
	}
	return nil
}

func ensureRole(ctx context.Context, tx pgx.Tx, role, password string) error {
	var exists bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = $1)`, role).Scan(&exists); err != nil {
		return fmt.Errorf("inspect role %q: %w", role, err)
	}
	ident := quoteIdentifier(role)
	if !exists {
		if password == "" {
			return fmt.Errorf("password is required to create role %q", role)
		}
		if strings.ContainsRune(password, '\x00') {
			return errors.New("role password contains a NUL byte")
		}
		if _, err := tx.Exec(ctx, `CREATE ROLE `+ident+` LOGIN PASSWORD `+quoteLiteral(password)+
			` NOSUPERUSER NOCREATEDB NOCREATEROLE NOBYPASSRLS NOINHERIT`); err != nil {
			return fmt.Errorf("create role %q: %w", role, err)
		}
		return nil
	}
	if _, err := tx.Exec(ctx, `ALTER ROLE `+ident+` LOGIN NOSUPERUSER NOCREATEDB NOCREATEROLE NOBYPASSRLS NOINHERIT`); err != nil {
		return fmt.Errorf("set attributes on role %q: %w", role, err)
	}
	return nil
}

func grantDatabaseAndSchema(ctx context.Context, tx pgx.Tx, options ProvisionOptions) error {
	database := quoteIdentifier(options.DatabaseName)
	migration := quoteIdentifier(options.MigrationRole)
	runtime := quoteIdentifier(options.RuntimeRole)
	loginRoles := []string{migration, runtime}
	if options.MaintenanceRole != "" {
		loginRoles = append(loginRoles, quoteIdentifier(options.MaintenanceRole))
	}
	loginList := strings.Join(loginRoles, ", ")
	statements := []string{
		`REVOKE TEMPORARY, CREATE ON DATABASE ` + database + ` FROM PUBLIC`,
		`REVOKE ALL PRIVILEGES ON DATABASE ` + database + ` FROM ` + loginList,
		`GRANT CONNECT ON DATABASE ` + database + ` TO ` + loginList,
		`REVOKE CREATE ON SCHEMA public FROM PUBLIC`,
		`REVOKE ALL PRIVILEGES ON SCHEMA public FROM ` + loginList,
		`GRANT USAGE ON SCHEMA public TO ` + loginList,
		`GRANT CREATE ON SCHEMA public TO ` + migration,
	}
	for _, statement := range statements {
		if _, err := tx.Exec(ctx, statement); err != nil {
			return fmt.Errorf("apply provisioning grant: %w", err)
		}
	}
	return nil
}

type relationOwner struct {
	name  string
	owner string
}

func hasApplicationTables(ctx context.Context, queryer schemaQueryer) (bool, error) {
	var exists bool
	if err := queryer.QueryRow(ctx, `SELECT EXISTS (
		SELECT 1 FROM pg_class c
		JOIN pg_namespace n ON n.oid = c.relnamespace
		WHERE n.nspname = 'public' AND c.relkind = 'r' AND c.relname = ANY($1)
	)`, applicationTableNames()).Scan(&exists); err != nil {
		return false, fmt.Errorf("inspect existing application tables: %w", err)
	}
	return exists, nil
}

func transferApplicationOwnership(ctx context.Context, tx pgx.Tx, targetRole string) error {
	if err := ValidateRoleName(targetRole); err != nil {
		return err
	}
	var targetExists bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = $1)`, targetRole).Scan(&targetExists); err != nil {
		return fmt.Errorf("inspect target role: %w", err)
	}
	if !targetExists {
		return fmt.Errorf("target role %q does not exist", targetRole)
	}
	var canCreate bool
	if err := tx.QueryRow(ctx, `SELECT has_schema_privilege($1, 'public', 'CREATE')`, targetRole).Scan(&canCreate); err != nil {
		return fmt.Errorf("inspect target schema privilege: %w", err)
	}
	if !canCreate {
		return fmt.Errorf("target role %q cannot create objects in public", targetRole)
	}
	if err := setProvisionTimeouts(ctx, tx); err != nil {
		return err
	}

	tables, err := relationOwners(ctx, tx, "public", "r", applicationTableNames())
	if err != nil {
		return err
	}
	if err := transferRelations(ctx, tx, "TABLE", tables, targetRole); err != nil {
		return err
	}
	if err := verifyRelationOwnership(ctx, tx, "public", "r", tables, targetRole); err != nil {
		return err
	}
	sequences, err := applicationSequences(ctx, tx, "public", applicationTableNames())
	if err != nil {
		return err
	}
	sequenceOwners, err := relationOwners(ctx, tx, "public", "S", sequences)
	if err != nil {
		return err
	}
	if err := transferRelations(ctx, tx, "SEQUENCE", sequenceOwners, targetRole); err != nil {
		return err
	}
	if err := verifyRelationOwnership(ctx, tx, "public", "S", sequenceOwners, targetRole); err != nil {
		return err
	}
	return nil
}

func verifyRelationOwnership(ctx context.Context, queryer schemaQueryer, schemaName, kind string, relations []relationOwner, targetRole string) error {
	if len(relations) == 0 {
		return nil
	}
	names := make([]string, 0, len(relations))
	for _, relation := range relations {
		names = append(names, relation.name)
	}
	owners, err := relationOwners(ctx, queryer, schemaName, kind, names)
	if err != nil {
		return err
	}
	if len(owners) != len(relations) {
		return fmt.Errorf("ownership verification found %d of %d relations", len(owners), len(relations))
	}
	for _, relation := range owners {
		if relation.owner != targetRole {
			return fmt.Errorf("relation %s is owned by %s, want %s", relation.name, relation.owner, targetRole)
		}
	}
	return nil
}

func relationOwners(ctx context.Context, queryer schemaQueryer, schemaName, kind string, names []string) ([]relationOwner, error) {
	if len(names) == 0 {
		return nil, nil
	}
	rows, err := queryer.Query(ctx, `SELECT c.relname, pg_get_userbyid(c.relowner)
		FROM pg_class c
		JOIN pg_namespace n ON n.oid = c.relnamespace
		WHERE n.nspname = $1 AND c.relkind = $2 AND c.relname = ANY($3)
		ORDER BY c.relname`, schemaName, kind, names)
	if err != nil {
		return nil, fmt.Errorf("inspect relation ownership: %w", err)
	}
	defer rows.Close()
	owners := make([]relationOwner, 0, len(names))
	for rows.Next() {
		var relation relationOwner
		if err := rows.Scan(&relation.name, &relation.owner); err != nil {
			return nil, fmt.Errorf("scan relation ownership: %w", err)
		}
		owners = append(owners, relation)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("inspect relation ownership: %w", err)
	}
	return owners, nil
}

func setProvisionTimeouts(ctx context.Context, tx pgx.Tx) error {
	for _, statement := range []string{
		`SET LOCAL lock_timeout = '5s'`,
		`SET LOCAL statement_timeout = '60s'`,
		`SET LOCAL idle_in_transaction_session_timeout = '90s'`,
	} {
		if _, err := tx.Exec(ctx, statement); err != nil {
			return fmt.Errorf("set provisioning timeout: %w", err)
		}
	}
	return nil
}

func cleanupMigrationMemberships(ctx context.Context, tx pgx.Tx, migrationRole, bootstrapRole string) error {
	rows, err := tx.Query(ctx, `SELECT member.rolname
		FROM pg_auth_members m
		JOIN pg_roles member ON member.oid = m.member
		JOIN pg_roles target ON target.oid = m.roleid
		WHERE target.rolname = $1
		ORDER BY member.rolname`, migrationRole)
	if err != nil {
		return fmt.Errorf("inspect members of migration role: %w", err)
	}
	var members []string
	for rows.Next() {
		var member string
		if err := rows.Scan(&member); err != nil {
			rows.Close()
			return fmt.Errorf("scan member of migration role: %w", err)
		}
		if member != bootstrapRole {
			members = append(members, member)
		}
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return fmt.Errorf("inspect members of migration role: %w", err)
	}
	rows.Close()
	for _, member := range members {
		if _, err := tx.Exec(ctx, `REVOKE `+quoteIdentifier(migrationRole)+` FROM `+quoteIdentifier(member)); err != nil {
			return fmt.Errorf("revoke migration role from %q: %w", member, err)
		}
	}

	rows, err = tx.Query(ctx, `SELECT target.rolname
		FROM pg_auth_members m
		JOIN pg_roles member ON member.oid = m.member
		JOIN pg_roles target ON target.oid = m.roleid
		WHERE member.rolname = $1
		ORDER BY target.rolname`, migrationRole)
	if err != nil {
		return fmt.Errorf("inspect migration role memberships: %w", err)
	}
	var targets []string
	for rows.Next() {
		var target string
		if err := rows.Scan(&target); err != nil {
			rows.Close()
			return fmt.Errorf("scan migration role membership: %w", err)
		}
		targets = append(targets, target)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return fmt.Errorf("inspect migration role memberships: %w", err)
	}
	rows.Close()
	for _, target := range targets {
		if _, err := tx.Exec(ctx, `REVOKE `+quoteIdentifier(target)+` FROM `+quoteIdentifier(migrationRole)); err != nil {
			return fmt.Errorf("revoke migration membership in %q: %w", target, err)
		}
	}
	return disableBootstrapSetAccess(ctx, tx, bootstrapRole, migrationRole)
}

type membershipGrant struct {
	grantor string
	admin   bool
	inherit bool
	set     bool
}

func disableBootstrapSetAccess(ctx context.Context, tx pgx.Tx, bootstrapRole, migrationRole string) error {
	grants, err := bootstrapMigrationGrants(ctx, tx, bootstrapRole, migrationRole)
	if err != nil {
		return err
	}
	var currentUser string
	var currentSuperuser bool
	if err := tx.QueryRow(ctx, `SELECT current_user, (SELECT rolsuper FROM pg_roles WHERE rolname = current_user)`).Scan(&currentUser, &currentSuperuser); err != nil {
		return fmt.Errorf("inspect provisioning role for bootstrap membership cleanup: %w", err)
	}
	for _, grant := range grants {
		if !grant.set {
			continue
		}
		if grant.grantor != currentUser && !currentSuperuser {
			return fmt.Errorf("bootstrap membership in %q has SET enabled and was granted by %q; role %q cannot disable SET without superuser privileges", migrationRole, grant.grantor, currentUser)
		}
		if _, err := tx.Exec(ctx, `GRANT `+quoteIdentifier(migrationRole)+` TO `+quoteIdentifier(bootstrapRole)+` WITH ADMIN `+sqlBool(grant.admin)+`, INHERIT `+sqlBool(grant.inherit)+`, SET FALSE`); err != nil {
			return fmt.Errorf("disable SET on bootstrap membership in %q: %w", migrationRole, err)
		}
	}

	grants, err = bootstrapMigrationGrants(ctx, tx, bootstrapRole, migrationRole)
	if err != nil {
		return err
	}
	for _, grant := range grants {
		if grant.set {
			return fmt.Errorf("bootstrap membership in %q still has SET enabled after cleanup", migrationRole)
		}
	}
	var canSet bool
	if err := tx.QueryRow(ctx, `SELECT pg_has_role($1, $2, 'SET')`, bootstrapRole, migrationRole).Scan(&canSet); err != nil {
		return fmt.Errorf("inspect effective bootstrap SET capability: %w", err)
	}
	if canSet && !currentSuperuser {
		return fmt.Errorf("bootstrap role %q still has effective SET access to %q after cleanup", bootstrapRole, migrationRole)
	}
	return nil
}

func bootstrapMigrationGrants(ctx context.Context, queryer schemaQueryer, bootstrapRole, migrationRole string) ([]membershipGrant, error) {
	rows, err := queryer.Query(ctx, `SELECT grantor.rolname, m.admin_option, m.inherit_option, m.set_option
		FROM pg_auth_members m
		JOIN pg_roles member ON member.oid = m.member
		JOIN pg_roles target ON target.oid = m.roleid
		JOIN pg_roles grantor ON grantor.oid = m.grantor
		WHERE member.rolname = $1 AND target.rolname = $2
		ORDER BY grantor.rolname`, bootstrapRole, migrationRole)
	if err != nil {
		return nil, fmt.Errorf("inspect bootstrap membership in migration role: %w", err)
	}
	defer rows.Close()
	var grants []membershipGrant
	for rows.Next() {
		var grant membershipGrant
		if err := rows.Scan(&grant.grantor, &grant.admin, &grant.inherit, &grant.set); err != nil {
			return nil, fmt.Errorf("scan bootstrap membership in migration role: %w", err)
		}
		grants = append(grants, grant)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("inspect bootstrap membership in migration role: %w", err)
	}
	return grants, nil
}

func transferRelations(ctx context.Context, tx pgx.Tx, kind string, relations []relationOwner, targetRole string) error {
	if len(relations) == 0 {
		return nil
	}
	byOwner := make(map[string][]string)
	for _, relation := range relations {
		if relation.owner == targetRole {
			continue
		}
		byOwner[relation.owner] = append(byOwner[relation.owner], relation.name)
	}
	for owner, names := range byOwner {
		if err := verifyOwnershipAuthority(ctx, tx, owner); err != nil {
			return err
		}
		usageGranted, err := grantTemporarySchemaUsage(ctx, tx, owner)
		if err != nil {
			return err
		}
		membership, err := grantTemporarySetMembership(ctx, tx, owner, targetRole)
		if err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `SET LOCAL ROLE `+quoteIdentifier(owner)); err != nil {
			return fmt.Errorf("assume owner role %q: %w", owner, err)
		}
		for _, name := range names {
			if _, err := tx.Exec(ctx, `ALTER `+kind+` `+qualifiedRelation("public", name)+` OWNER TO `+quoteIdentifier(targetRole)); err != nil {
				return fmt.Errorf("transfer %s %s ownership: %w", strings.ToLower(kind), name, err)
			}
		}
		if _, err := tx.Exec(ctx, `RESET ROLE`); err != nil {
			return fmt.Errorf("restore provisioning role: %w", err)
		}
		if err := membership.restore(ctx, tx); err != nil {
			return err
		}
		if usageGranted {
			if _, err := tx.Exec(ctx, `REVOKE USAGE ON SCHEMA public FROM `+quoteIdentifier(owner)); err != nil {
				return fmt.Errorf("revoke temporary schema USAGE from %q: %w", owner, err)
			}
		}
	}
	return nil
}

func grantTemporarySchemaUsage(ctx context.Context, tx pgx.Tx, role string) (bool, error) {
	var allowed bool
	if err := tx.QueryRow(ctx, `SELECT has_schema_privilege($1, 'public', 'USAGE')`, role).Scan(&allowed); err != nil {
		return false, fmt.Errorf("inspect schema USAGE for %q: %w", role, err)
	}
	if allowed {
		return false, nil
	}
	if _, err := tx.Exec(ctx, `GRANT USAGE ON SCHEMA public TO `+quoteIdentifier(role)); err != nil {
		return false, fmt.Errorf("grant temporary schema USAGE to %q: %w", role, err)
	}
	return true, nil
}

func verifyOwnershipAuthority(ctx context.Context, tx pgx.Tx, owner string) error {
	var currentUser string
	if err := tx.QueryRow(ctx, `SELECT current_user`).Scan(&currentUser); err != nil {
		return fmt.Errorf("inspect current provisioning role: %w", err)
	}
	if currentUser == owner {
		return nil
	}
	allowed, err := roleCanSet(ctx, tx, currentUser, owner)
	if err != nil {
		return err
	}
	if !allowed {
		return fmt.Errorf("role %q cannot assume current owner %q", currentUser, owner)
	}
	return nil
}

type temporaryMembership struct {
	member  string
	role    string
	granted bool
	existed bool
	admin   bool
	inherit bool
}

func grantTemporarySetMembership(ctx context.Context, tx pgx.Tx, member, role string) (temporaryMembership, error) {
	change := temporaryMembership{member: member, role: role}
	if member == role {
		return change, nil
	}
	var admin, inherit, set bool
	err := tx.QueryRow(ctx, `SELECT m.admin_option, m.inherit_option, m.set_option
		FROM pg_auth_members m
		JOIN pg_roles member ON member.oid = m.member
		JOIN pg_roles target ON target.oid = m.roleid
		WHERE member.rolname = $1 AND target.rolname = $2`, member, role).Scan(&admin, &inherit, &set)
	if errors.Is(err, pgx.ErrNoRows) {
		if _, err := tx.Exec(ctx, `GRANT `+quoteIdentifier(role)+` TO `+quoteIdentifier(member)+` WITH ADMIN FALSE, INHERIT FALSE, SET TRUE`); err != nil {
			return change, fmt.Errorf("grant temporary membership of %q to %q: %w", role, member, err)
		}
		change.granted = true
		return change, nil
	}
	if err != nil {
		return change, fmt.Errorf("inspect membership of %q in %q: %w", member, role, err)
	}
	if set {
		return change, nil
	}
	// Grant a separate temporary membership when the existing membership was
	// granted by another role. PostgreSQL 16 allows this even when the
	// existing membership has ADMIN option that the current role cannot
	// re-grant to its own grantor.
	if _, err := tx.Exec(ctx, `GRANT `+quoteIdentifier(role)+` TO `+quoteIdentifier(member)+` WITH ADMIN FALSE, INHERIT FALSE, SET TRUE`); err != nil {
		return change, fmt.Errorf("enable temporary SET for %q in %q: %w", member, role, err)
	}
	change.granted = true
	change.existed = true
	change.admin = admin
	change.inherit = inherit
	return change, nil
}

func (change temporaryMembership) restore(ctx context.Context, tx pgx.Tx) error {
	if !change.granted {
		return nil
	}
	if _, err := tx.Exec(ctx, `REVOKE `+quoteIdentifier(change.role)+` FROM `+quoteIdentifier(change.member)); err != nil {
		return fmt.Errorf("revoke temporary membership of %q from %q: %w", change.role, change.member, err)
	}
	var remaining int
	if err := tx.QueryRow(ctx, `SELECT count(*)
		FROM pg_auth_members m
		JOIN pg_roles member ON member.oid = m.member
		JOIN pg_roles target ON target.oid = m.roleid
		WHERE member.rolname = $1 AND target.rolname = $2`, change.member, change.role).Scan(&remaining); err != nil {
		return fmt.Errorf("inspect restored membership of %q in %q: %w", change.member, change.role, err)
	}
	if !change.existed {
		if remaining != 0 {
			return fmt.Errorf("temporary membership of %q in %q remains after revoke", change.member, change.role)
		}
		return nil
	}
	if remaining != 0 {
		return nil
	}
	if _, err := tx.Exec(ctx, `GRANT `+quoteIdentifier(change.role)+` TO `+quoteIdentifier(change.member)+` WITH ADMIN `+sqlBool(change.admin)+`, INHERIT `+sqlBool(change.inherit)+`, SET FALSE`); err != nil {
		return fmt.Errorf("restore membership options for %q in %q: %w", change.member, change.role, err)
	}
	return nil
}

func sqlBool(value bool) string {
	if value {
		return "TRUE"
	}
	return "FALSE"
}

func roleCanSet(ctx context.Context, queryer schemaQueryer, role, target string) (bool, error) {
	var superuser bool
	if err := queryer.QueryRow(ctx, `SELECT rolsuper FROM pg_roles WHERE rolname = $1`, role).Scan(&superuser); err != nil {
		return false, fmt.Errorf("inspect role %q: %w", role, err)
	}
	if superuser {
		return true, nil
	}
	var allowed bool
	if err := queryer.QueryRow(ctx, `SELECT pg_has_role($1, $2, 'SET')`, role, target).Scan(&allowed); err != nil {
		return false, fmt.Errorf("inspect role membership %q -> %q: %w", role, target, err)
	}
	return allowed, nil
}

func quoteLiteral(value string) string {
	return "'" + strings.ReplaceAll(value, "'", "''") + "'"
}
