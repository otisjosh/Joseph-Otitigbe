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
	Mode              ProvisionMode
	BootstrapRole     string
	MigrationRole     string
	RuntimeRole       string
	MigrationPassword string
	RuntimePassword   string
	DatabaseName      string
}

var roleNamePattern = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

func ValidateRoleName(role string) error {
	if !roleNamePattern.MatchString(role) {
		return fmt.Errorf("role name %q is not a simple PostgreSQL identifier", role)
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
	for _, role := range []string{options.BootstrapRole, options.MigrationRole, options.RuntimeRole} {
		if err := ValidateRoleName(role); err != nil {
			return err
		}
	}
	if strings.TrimSpace(options.DatabaseName) == "" {
		return errors.New("database name is required")
	}

	tx, err := pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("begin provisioning transaction: %w", err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()

	var currentUser string
	if err := tx.QueryRow(ctx, `SELECT current_user`).Scan(&currentUser); err != nil {
		return fmt.Errorf("inspect provisioning role: %w", err)
	}
	if currentUser != options.BootstrapRole {
		return fmt.Errorf("provisioning must run as %q, not %q", options.BootstrapRole, currentUser)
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
	if err := grantDatabaseAndSchema(ctx, tx, options); err != nil {
		return err
	}
	if options.Mode == ProvisionUpgrade {
		if err := transferApplicationOwnership(ctx, tx, options.MigrationRole); err != nil {
			return err
		}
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
	statements := []string{
		`REVOKE TEMPORARY, CREATE ON DATABASE ` + database + ` FROM PUBLIC`,
		`REVOKE ALL PRIVILEGES ON DATABASE ` + database + ` FROM ` + migration + `, ` + runtime,
		`GRANT CONNECT ON DATABASE ` + database + ` TO ` + migration + `, ` + runtime,
		`REVOKE ALL PRIVILEGES ON SCHEMA public FROM PUBLIC`,
		`REVOKE ALL PRIVILEGES ON SCHEMA public FROM ` + migration + `, ` + runtime,
		`GRANT USAGE ON SCHEMA public TO ` + migration + `, ` + runtime,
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
	if _, err := tx.Exec(ctx, `SET LOCAL lock_timeout = '5s'`); err != nil {
		return fmt.Errorf("set ownership lock timeout: %w", err)
	}
	if _, err := tx.Exec(ctx, `SET LOCAL statement_timeout = '60s'`); err != nil {
		return fmt.Errorf("set ownership statement timeout: %w", err)
	}

	tables, err := relationOwners(ctx, tx, "public", "r", applicationTableNames())
	if err != nil {
		return err
	}
	if err := transferRelations(ctx, tx, "TABLE", tables, targetRole); err != nil {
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
		if err := verifyOwnershipAuthority(ctx, tx, owner, targetRole); err != nil {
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
	}
	return nil
}

func verifyOwnershipAuthority(ctx context.Context, tx pgx.Tx, owner, target string) error {
	var currentUser string
	if err := tx.QueryRow(ctx, `SELECT current_user`).Scan(&currentUser); err != nil {
		return fmt.Errorf("inspect current provisioning role: %w", err)
	}
	if currentUser != owner {
		allowed, err := roleCanSet(ctx, tx, currentUser, owner)
		if err != nil {
			return err
		}
		if !allowed {
			return fmt.Errorf("role %q cannot assume current owner %q", currentUser, owner)
		}
	}
	if owner != target {
		allowed, err := roleCanSet(ctx, tx, owner, target)
		if err != nil {
			return err
		}
		if !allowed {
			return fmt.Errorf("owner %q cannot assume target owner %q", owner, target)
		}
	}
	return nil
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
