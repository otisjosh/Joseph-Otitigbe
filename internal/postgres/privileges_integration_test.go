package postgres

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

type provisionTestDatabase struct {
	adminURL     string
	databaseURL  string
	databaseName string
	adminPool    *pgxpool.Pool
	adminRole    string
	migration    string
	runtime      string
	bootstrap    string
	maintenance  string
	migPass      string
	runPass      string
	maintPass    string
}

func newProvisionTestDatabase(t *testing.T) *provisionTestDatabase {
	t.Helper()
	adminURL := os.Getenv("ATLAS_TEST_ADMIN_DATABASE_URL")
	if adminURL == "" {
		adminURL = os.Getenv("DATABASE_URL")
	}
	if adminURL == "" {
		t.Skip("DATABASE_URL is not set; PostgreSQL privilege integration test skipped")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	adminPool, err := pgxpool.New(ctx, adminURL)
	if err != nil {
		t.Fatalf("connect privilege-test admin database: %v", err)
	}
	var adminRole string
	if err := adminPool.QueryRow(ctx, `SELECT current_user`).Scan(&adminRole); err != nil {
		adminPool.Close()
		t.Fatalf("inspect privilege-test admin role: %v", err)
	}
	suffix := randomSuffix(t)
	databaseName := "atlas_priv_" + suffix
	migrationRole := "atlas_mig_" + suffix
	runtimeRole := "atlas_run_" + suffix
	bootstrapRole := "atlas_boot_" + suffix
	maintenanceRole := "atlas_mnt_" + suffix
	migPass := randomPassword(t)
	runPass := randomPassword(t)
	maintPass := randomPassword(t)
	if _, err := adminPool.Exec(ctx, `CREATE DATABASE `+pgx.Identifier{databaseName}.Sanitize()); err != nil {
		adminPool.Close()
		t.Skipf("privilege-test database creation unavailable: %v", err)
	}
	databaseURL := replaceDatabaseURL(t, adminURL, databaseName)
	testDB := &provisionTestDatabase{
		adminURL: adminURL, databaseURL: databaseURL, databaseName: databaseName,
		adminPool: adminPool, adminRole: adminRole, migration: migrationRole,
		runtime: runtimeRole, bootstrap: bootstrapRole, maintenance: maintenanceRole,
		migPass: migPass, runPass: runPass, maintPass: maintPass,
	}
	t.Cleanup(func() {
		cleanupCtx, cleanupCancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cleanupCancel()
		_, _ = adminPool.Exec(cleanupCtx, `DROP DATABASE IF EXISTS `+pgx.Identifier{databaseName}.Sanitize()+` WITH (FORCE)`)
		for _, role := range []string{migrationRole, runtimeRole, bootstrapRole, maintenanceRole} {
			_, _ = adminPool.Exec(cleanupCtx, `DROP ROLE IF EXISTS `+pgx.Identifier{role}.Sanitize())
		}
		adminPool.Close()
	})
	return testDB
}

func (db *provisionTestDatabase) provision(t *testing.T, mode ProvisionMode, migrationPassword, runtimePassword string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	pool, err := pgxpool.New(ctx, db.databaseURL)
	if err != nil {
		t.Fatalf("connect provisioning database: %v", err)
	}
	defer pool.Close()
	if err := Provision(ctx, pool, ProvisionOptions{
		Mode:                mode,
		BootstrapRole:       db.adminRole,
		MigrationRole:       db.migration,
		RuntimeRole:         db.runtime,
		MaintenanceRole:     db.maintenance,
		MigrationPassword:   migrationPassword,
		RuntimePassword:     runtimePassword,
		MaintenancePassword: db.maintPass,
		DatabaseName:        db.databaseName,
	}); err != nil {
		t.Fatalf("Provision(%s) error = %v", mode, err)
	}
}

func (db *provisionTestDatabase) migrationURL() string {
	return replaceUserPassword(nil, db.databaseURL, db.migration, db.migPass)
}

func (db *provisionTestDatabase) runtimeURL() string {
	return replaceUserPassword(nil, db.databaseURL, db.runtime, db.runPass)
}

func (db *provisionTestDatabase) maintenanceURL() string {
	return replaceUserPassword(nil, db.databaseURL, db.maintenance, db.maintPass)
}

func (db *provisionTestDatabase) migrate(t *testing.T) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	pool, err := pgxpool.New(ctx, db.migrationURL())
	if err != nil {
		t.Fatalf("connect migration database: %v", err)
	}
	defer pool.Close()
	if err := VerifyMigrationPrivileges(ctx, pool, MigrationPrivilegeOptions{Role: db.migration, Database: db.databaseName}); err != nil {
		t.Fatalf("VerifyMigrationPrivileges() error = %v", err)
	}
	if _, err := Migrate(ctx, pool, DefaultMigrationOptions()); err != nil {
		t.Fatalf("Migrate() error = %v", err)
	}
	if err := ReconcileRuntimePrivileges(ctx, pool, db.runtime); err != nil {
		t.Fatalf("ReconcileRuntimePrivileges() error = %v", err)
	}
	if err := ReconcileMaintenancePrivileges(ctx, pool, db.maintenance); err != nil {
		t.Fatalf("ReconcileMaintenancePrivileges() error = %v", err)
	}
}

func (db *provisionTestDatabase) verifyMaintenance(t *testing.T) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	pool, err := pgxpool.New(ctx, db.maintenanceURL())
	if err != nil {
		t.Fatalf("connect maintenance database: %v", err)
	}
	defer pool.Close()
	if err := VerifyMaintenancePrivileges(ctx, pool, MaintenancePrivilegeOptions{
		Role:     db.maintenance,
		Database: db.databaseName,
	}); err != nil {
		t.Fatalf("VerifyMaintenancePrivileges() error = %v", err)
	}
}

func (db *provisionTestDatabase) verifyRuntime(t *testing.T) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	pool, err := pgxpool.New(ctx, db.runtimeURL())
	if err != nil {
		t.Fatalf("connect runtime database: %v", err)
	}
	defer pool.Close()
	if err := VerifyRuntimePrivileges(ctx, pool, RuntimePrivilegeOptions{
		Role:          db.runtime,
		Database:      db.databaseName,
		MigrationRole: db.migration,
		BootstrapRole: db.adminRole,
	}); err != nil {
		t.Fatalf("VerifyRuntimePrivileges() error = %v", err)
	}
}

func TestProvisionFreshAndMigrateWithSeparateRoles(t *testing.T) {
	db := newProvisionTestDatabase(t)
	db.provision(t, ProvisionFresh, db.migPass, db.runPass)
	db.migrate(t)
	db.verifyRuntime(t)
	db.verifyMaintenance(t)

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	pool, err := pgxpool.New(ctx, db.runtimeURL())
	if err != nil {
		t.Fatalf("connect runtime database: %v", err)
	}
	defer pool.Close()
	if _, err := pool.Exec(ctx, `INSERT INTO atlas_records (name, email) VALUES ('runtime', 'runtime@example.test')`); err != nil {
		t.Fatalf("runtime insert error = %v", err)
	}
	var count int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM atlas_schema_migrations`).Scan(&count); err != nil {
		t.Fatalf("runtime ledger read error = %v", err)
	}
	if count != len(migrations) {
		t.Fatalf("ledger count = %d, want %d", count, len(migrations))
	}
}

func TestProvisionFreshRejectsExistingTables(t *testing.T) {
	db := newProvisionTestDatabase(t)
	db.provision(t, ProvisionUpgrade, db.migPass, db.runPass)
	db.migrate(t)

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	pool, err := pgxpool.New(ctx, db.databaseURL)
	if err != nil {
		t.Fatalf("connect provisioning database: %v", err)
	}
	defer pool.Close()
	err = Provision(ctx, pool, ProvisionOptions{
		Mode:              ProvisionFresh,
		BootstrapRole:     db.adminRole,
		MigrationRole:     db.migration,
		RuntimeRole:       db.runtime,
		MigrationPassword: db.migPass,
		RuntimePassword:   db.runPass,
		DatabaseName:      db.databaseName,
	})
	if err == nil || !strings.Contains(err.Error(), "existing application tables") {
		t.Fatalf("fresh Provision() error = %v, want existing-table error", err)
	}
}

func TestProvisionRejectsDuplicateRolesBeforeChanges(t *testing.T) {
	db := newProvisionTestDatabase(t)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	pool, err := pgxpool.New(ctx, db.databaseURL)
	if err != nil {
		t.Fatalf("connect provisioning database: %v", err)
	}
	defer pool.Close()

	cases := []struct {
		name      string
		migration string
		runtime   string
	}{
		{name: "bootstrap_equals_migration", migration: db.adminRole, runtime: db.runtime},
		{name: "bootstrap_equals_runtime", migration: db.migration, runtime: db.adminRole},
		{name: "migration_equals_runtime", migration: db.migration, runtime: db.migration},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := Provision(ctx, pool, ProvisionOptions{
				Mode:              ProvisionFresh,
				BootstrapRole:     db.adminRole,
				MigrationRole:     tc.migration,
				RuntimeRole:       tc.runtime,
				MigrationPassword: db.migPass,
				RuntimePassword:   db.runPass,
				DatabaseName:      db.databaseName,
			})
			if err == nil || !strings.Contains(err.Error(), "must be different") {
				t.Fatalf("Provision() error = %v, want distinct-role error", err)
			}
		})
	}
	var created int
	if err := db.adminPool.QueryRow(ctx, `SELECT count(*) FROM pg_roles WHERE rolname = ANY($1)`, []string{db.migration, db.runtime}).Scan(&created); err != nil {
		t.Fatalf("inspect roles after duplicate rejection: %v", err)
	}
	if created != 0 {
		t.Fatalf("duplicate-role rejection created %d roles", created)
	}
}

func TestProvisionRejectsMismatchedDatabaseBeforeChanges(t *testing.T) {
	db := newProvisionTestDatabase(t)
	db.provision(t, ProvisionFresh, db.migPass, db.runPass)
	db.migrate(t)

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	testPool, err := pgxpool.New(ctx, db.databaseURL)
	if err != nil {
		t.Fatalf("connect per-test database: %v", err)
	}
	defer testPool.Close()
	runtimePool, err := pgxpool.New(ctx, db.runtimeURL())
	if err != nil {
		t.Fatalf("connect runtime database: %v", err)
	}
	defer runtimePool.Close()
	if _, err := runtimePool.Exec(ctx, `INSERT INTO atlas_records (name, email) VALUES ('identity', 'identity@example.test')`); err != nil {
		t.Fatalf("insert identity record: %v", err)
	}
	var ownerBefore string
	if err := testPool.QueryRow(ctx, `SELECT pg_get_userbyid(c.relowner)
FROM pg_class c JOIN pg_namespace n ON n.oid = c.relnamespace
WHERE n.nspname = 'public' AND c.relname = 'atlas_records'`).Scan(&ownerBefore); err != nil {
		t.Fatalf("inspect owner before mismatch: %v", err)
	}
	var insertBefore bool
	if err := testPool.QueryRow(ctx, `SELECT has_table_privilege($1, 'public.atlas_records', 'INSERT')`, db.runtime).Scan(&insertBefore); err != nil {
		t.Fatalf("inspect runtime INSERT before mismatch: %v", err)
	}

	err = Provision(ctx, testPool, ProvisionOptions{
		Mode:              ProvisionUpgrade,
		BootstrapRole:     db.adminRole,
		MigrationRole:     db.migration,
		RuntimeRole:       db.runtime,
		MigrationPassword: db.migPass,
		RuntimePassword:   db.runPass,
		DatabaseName:      db.databaseName + "_wrong",
	})
	if err == nil || !strings.Contains(err.Error(), "does not match") {
		t.Fatalf("Provision() error = %v, want database identity error", err)
	}

	var ownerAfter string
	if err := testPool.QueryRow(ctx, `SELECT pg_get_userbyid(c.relowner)
FROM pg_class c JOIN pg_namespace n ON n.oid = c.relnamespace
WHERE n.nspname = 'public' AND c.relname = 'atlas_records'`).Scan(&ownerAfter); err != nil {
		t.Fatalf("inspect owner after mismatch: %v", err)
	}
	if ownerAfter != ownerBefore || ownerAfter != db.migration {
		t.Fatalf("owner changed from %q to %q after mismatch", ownerBefore, ownerAfter)
	}
	var records int
	if err := testPool.QueryRow(ctx, `SELECT count(*) FROM atlas_records`).Scan(&records); err != nil {
		t.Fatalf("count records after mismatch: %v", err)
	}
	if records != 1 {
		t.Fatalf("record count after mismatch = %d, want 1", records)
	}
	var insertAfter bool
	if err := testPool.QueryRow(ctx, `SELECT has_table_privilege($1, 'public.atlas_records', 'INSERT')`, db.runtime).Scan(&insertAfter); err != nil {
		t.Fatalf("inspect runtime INSERT after mismatch: %v", err)
	}
	if insertAfter != insertBefore {
		t.Fatalf("runtime INSERT changed from %t to %t after mismatch", insertBefore, insertAfter)
	}
	db.verifyRuntime(t)
}

func TestMigrationRoleMembershipIsRejected(t *testing.T) {
	db := newProvisionTestDatabase(t)
	db.provision(t, ProvisionFresh, db.migPass, db.runPass)
	db.migrate(t)

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	migrationPool, err := pgxpool.New(ctx, db.migrationURL())
	if err != nil {
		t.Fatalf("connect migration database: %v", err)
	}
	defer migrationPool.Close()
	options := MigrationPrivilegeOptions{Role: db.migration, Database: db.databaseName}
	if err := VerifyMigrationPrivileges(ctx, migrationPool, options); err != nil {
		t.Fatalf("VerifyMigrationPrivileges() before membership error = %v", err)
	}
	if _, err := db.adminPool.Exec(ctx, `GRANT `+quoteIdentifier(db.adminRole)+` TO `+quoteIdentifier(db.migration)+` WITH ADMIN FALSE, INHERIT FALSE, SET TRUE`); err != nil {
		t.Fatalf("grant migration membership: %v", err)
	}
	err = VerifyMigrationPrivileges(ctx, migrationPool, options)
	if !errors.Is(err, ErrMigrationPrivilegesInsufficient) {
		t.Fatalf("migration membership error = %v, want ErrMigrationPrivilegesInsufficient", err)
	}
	var canSet bool
	if err := migrationPool.QueryRow(ctx, `SELECT pg_has_role(current_user, $1, 'SET')`, db.adminRole).Scan(&canSet); err != nil {
		t.Fatalf("inspect migration SET capability: %v", err)
	}
	if !canSet {
		t.Fatal("migration role cannot SET ROLE to bootstrap despite membership")
	}
	if _, err := db.adminPool.Exec(ctx, `REVOKE `+quoteIdentifier(db.adminRole)+` FROM `+quoteIdentifier(db.migration)); err != nil {
		t.Fatalf("revoke migration membership: %v", err)
	}
	if err := VerifyMigrationPrivileges(ctx, migrationPool, options); err != nil {
		t.Fatalf("VerifyMigrationPrivileges() after membership revoke error = %v", err)
	}
}

func TestProvisionCleansUnexpectedMigrationMembership(t *testing.T) {
	db := newProvisionTestDatabase(t)
	db.provision(t, ProvisionFresh, db.migPass, db.runPass)
	db.migrate(t)

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if _, err := db.adminPool.Exec(ctx, `GRANT `+quoteIdentifier(db.adminRole)+` TO `+quoteIdentifier(db.migration)+` WITH ADMIN FALSE, INHERIT FALSE, SET TRUE`); err != nil {
		t.Fatalf("grant unexpected migration membership: %v", err)
	}
	db.provision(t, ProvisionUpgrade, db.migPass, db.runPass)
	var memberships int
	if err := db.adminPool.QueryRow(ctx, `SELECT count(*)
FROM pg_auth_members m
JOIN pg_roles member ON member.oid = m.member
WHERE member.rolname = $1`, db.migration).Scan(&memberships); err != nil {
		t.Fatalf("inspect cleaned migration memberships: %v", err)
	}
	if memberships != 0 {
		t.Fatalf("provisioning left %d migration membership(s)", memberships)
	}
	migrationPool, err := pgxpool.New(ctx, db.migrationURL())
	if err != nil {
		t.Fatalf("connect migration database after cleanup: %v", err)
	}
	defer migrationPool.Close()
	if err := VerifyMigrationPrivileges(ctx, migrationPool, MigrationPrivilegeOptions{Role: db.migration, Database: db.databaseName}); err != nil {
		t.Fatalf("VerifyMigrationPrivileges() after cleanup error = %v", err)
	}
}

func TestProvisionUpgradeUsesTemporaryMembershipForLegacyOwner(t *testing.T) {
	db := newProvisionTestDatabase(t)
	db.provision(t, ProvisionFresh, db.migPass, db.runPass)
	db.migrate(t)

	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	testPool, err := pgxpool.New(ctx, db.databaseURL)
	if err != nil {
		t.Fatalf("connect per-test database: %v", err)
	}
	defer testPool.Close()
	legacy := "atlas_legacy_" + randomSuffix(t)
	if _, err := db.adminPool.Exec(ctx, `CREATE ROLE `+quoteIdentifier(legacy)+` LOGIN`); err != nil {
		t.Fatalf("create legacy owner: %v", err)
	}
	t.Cleanup(func() {
		cleanupCtx, cleanupCancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cleanupCancel()
		_, _ = db.adminPool.Exec(cleanupCtx, `DROP ROLE IF EXISTS `+quoteIdentifier(legacy))
	})
	if _, err := testPool.Exec(ctx, `ALTER TABLE public.atlas_records OWNER TO `+quoteIdentifier(legacy)); err != nil {
		t.Fatalf("assign legacy table ownership: %v", err)
	}
	rows, err := testPool.Query(ctx, `SELECT c.relname
FROM pg_class c JOIN pg_namespace n ON n.oid = c.relnamespace
WHERE n.nspname = 'public' AND c.relkind = 'S' AND c.relname LIKE 'atlas\_%' ESCAPE '\'`)
	if err != nil {
		t.Fatalf("list application sequences: %v", err)
	}
	var sequences []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			rows.Close()
			t.Fatalf("scan application sequence: %v", err)
		}
		sequences = append(sequences, name)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		t.Fatalf("list application sequences: %v", err)
	}
	rows.Close()

	db.provision(t, ProvisionUpgrade, db.migPass, db.runPass)
	var tableOwner string
	if err := testPool.QueryRow(ctx, `SELECT pg_get_userbyid(c.relowner)
FROM pg_class c JOIN pg_namespace n ON n.oid = c.relnamespace
WHERE n.nspname = 'public' AND c.relname = 'atlas_records'`).Scan(&tableOwner); err != nil {
		t.Fatalf("inspect final table owner: %v", err)
	}
	if tableOwner != db.migration {
		t.Fatalf("final table owner = %q, want %q", tableOwner, db.migration)
	}
	for _, name := range sequences {
		var owner string
		if err := testPool.QueryRow(ctx, `SELECT pg_get_userbyid(c.relowner)
FROM pg_class c JOIN pg_namespace n ON n.oid = c.relnamespace
WHERE n.nspname = 'public' AND c.relkind = 'S' AND c.relname = $1`, name).Scan(&owner); err != nil {
			t.Fatalf("inspect final sequence owner %q: %v", name, err)
		}
		if owner != db.migration {
			t.Fatalf("final sequence %q owner = %q, want %q", name, owner, db.migration)
		}
	}
	var memberships int
	if err := db.adminPool.QueryRow(ctx, `SELECT count(*)
FROM pg_auth_members m
JOIN pg_roles member ON member.oid = m.member
JOIN pg_roles target ON target.oid = m.roleid
WHERE member.rolname = $1 AND target.rolname = $2`, legacy, db.migration).Scan(&memberships); err != nil {
		t.Fatalf("inspect temporary membership cleanup: %v", err)
	}
	if memberships != 0 {
		t.Fatalf("legacy owner retains %d membership(s) in migration role", memberships)
	}
	db.migrate(t)
	db.verifyRuntime(t)
}

func TestCleanupRejectsCreatorMembershipWithSetEnabled(t *testing.T) {
	adminURL := os.Getenv("ATLAS_TEST_ADMIN_DATABASE_URL")
	if adminURL == "" {
		adminURL = os.Getenv("DATABASE_URL")
	}
	if adminURL == "" {
		t.Skip("DATABASE_URL is not set; PostgreSQL privilege integration test skipped")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	adminPool, err := pgxpool.New(ctx, adminURL)
	if err != nil {
		t.Fatalf("connect creator-membership test admin database: %v", err)
	}
	suffix := randomSuffix(t)
	creatorRole := "atlas_creator_boot_" + suffix
	migrationRole := "atlas_creator_mig_" + suffix
	creatorPassword := randomPassword(t)
	migrationPassword := randomPassword(t)
	if _, err := adminPool.Exec(ctx, `CREATE ROLE `+quoteIdentifier(creatorRole)+` LOGIN PASSWORD `+quoteLiteral(creatorPassword)+
		` CREATEROLE NOSUPERUSER NOCREATEDB NOBYPASSRLS NOINHERIT`); err != nil {
		adminPool.Close()
		t.Skipf("creator-membership role creation unavailable: %v", err)
	}
	t.Cleanup(func() {
		cleanupCtx, cleanupCancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cleanupCancel()
		for _, role := range []string{migrationRole, creatorRole} {
			_, _ = adminPool.Exec(cleanupCtx, `DROP ROLE IF EXISTS `+quoteIdentifier(role))
		}
		adminPool.Close()
	})

	creatorPool, err := pgxpool.New(ctx, replaceUserPassword(t, adminURL, creatorRole, creatorPassword))
	if err != nil {
		t.Fatalf("connect creator-membership database: %v", err)
	}
	defer creatorPool.Close()
	if _, err := creatorPool.Exec(ctx, `CREATE ROLE `+quoteIdentifier(migrationRole)+` LOGIN PASSWORD `+quoteLiteral(migrationPassword)+
		` NOSUPERUSER NOCREATEDB NOCREATEROLE NOBYPASSRLS NOINHERIT`); err != nil {
		t.Fatalf("create migration role as creator: %v", err)
	}
	if _, err := adminPool.Exec(ctx, `GRANT `+quoteIdentifier(migrationRole)+` TO `+quoteIdentifier(creatorRole)+` WITH ADMIN TRUE, INHERIT FALSE, SET TRUE`); err != nil {
		t.Fatalf("enable creator ADMIN and SET membership: %v", err)
	}

	tx, err := creatorPool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin creator cleanup transaction: %v", err)
	}
	err = cleanupMigrationMemberships(ctx, tx, migrationRole, creatorRole)
	_ = tx.Rollback(context.Background())
	if err == nil || !strings.Contains(err.Error(), "cannot disable SET") {
		t.Fatalf("cleanupMigrationMemberships() error = %v, want grantor restriction error", err)
	}
	var grantor string
	var admin, inherit, set bool
	if err := adminPool.QueryRow(ctx, `SELECT grantor.rolname, m.admin_option, m.inherit_option, m.set_option
FROM pg_auth_members m
JOIN pg_roles member ON member.oid = m.member
JOIN pg_roles target ON target.oid = m.roleid
JOIN pg_roles grantor ON grantor.oid = m.grantor
WHERE member.rolname = $1 AND target.rolname = $2`, creatorRole, migrationRole).Scan(&grantor, &admin, &inherit, &set); err != nil {
		t.Fatalf("inspect creator membership after failure: %v", err)
	}
	if !admin || !set || inherit {
		t.Fatalf("creator membership after failed cleanup = admin:%t inherit:%t set:%t grantor:%s", admin, inherit, set, grantor)
	}
	var canSet bool
	if err := adminPool.QueryRow(ctx, `SELECT pg_has_role($1, $2, 'SET')`, creatorRole, migrationRole).Scan(&canSet); err != nil {
		t.Fatalf("inspect creator SET capability: %v", err)
	}
	if !canSet {
		t.Fatal("creator membership unexpectedly lost SET access")
	}
}

func TestProvisionDisablesBootstrapSetAndPreservesAdmin(t *testing.T) {
	db := newProvisionTestDatabase(t)
	db.provision(t, ProvisionFresh, db.migPass, db.runPass)

	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	var superuser bool
	if err := db.adminPool.QueryRow(ctx, `SELECT rolsuper FROM pg_roles WHERE rolname = $1`, db.adminRole).Scan(&superuser); err != nil {
		t.Fatalf("inspect bootstrap superuser attribute: %v", err)
	}
	if !superuser {
		t.Skip("bootstrap admin role is not a superuser; SET option update requires superuser")
	}
	if _, err := db.adminPool.Exec(ctx, `GRANT `+quoteIdentifier(db.migration)+` TO `+quoteIdentifier(db.adminRole)+` WITH ADMIN TRUE, INHERIT FALSE, SET TRUE`); err != nil {
		t.Fatalf("enable bootstrap ADMIN and SET membership: %v", err)
	}
	db.provision(t, ProvisionUpgrade, db.migPass, db.runPass)
	assertBootstrapMembership := func() {
		t.Helper()
		var grantor string
		var admin, inherit, set bool
		if err := db.adminPool.QueryRow(ctx, `SELECT grantor.rolname, m.admin_option, m.inherit_option, m.set_option
FROM pg_auth_members m
JOIN pg_roles member ON member.oid = m.member
JOIN pg_roles target ON target.oid = m.roleid
JOIN pg_roles grantor ON grantor.oid = m.grantor
WHERE member.rolname = $1 AND target.rolname = $2`, db.adminRole, db.migration).Scan(&grantor, &admin, &inherit, &set); err != nil {
			t.Fatalf("inspect bootstrap membership: %v", err)
		}
		if !admin || inherit || set {
			t.Fatalf("bootstrap membership = admin:%t inherit:%t set:%t grantor:%s", admin, inherit, set, grantor)
		}
	}
	assertBootstrapMembership()
	db.provision(t, ProvisionUpgrade, db.migPass, db.runPass)
	assertBootstrapMembership()
}

func TestProvisionUpgradeWithNonSuperuserBootstrap(t *testing.T) {
	adminURL := os.Getenv("ATLAS_TEST_ADMIN_DATABASE_URL")
	if adminURL == "" {
		adminURL = os.Getenv("DATABASE_URL")
	}
	if adminURL == "" {
		t.Skip("DATABASE_URL is not set; PostgreSQL privilege integration test skipped")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	adminPool, err := pgxpool.New(ctx, adminURL)
	if err != nil {
		t.Fatalf("connect non-superuser test admin database: %v", err)
	}
	suffix := randomSuffix(t)
	databaseName := "atlas_ns_" + suffix
	bootstrapRole := "atlas_ns_boot_" + suffix
	migrationRole := "atlas_ns_mig_" + suffix
	runtimeRole := "atlas_ns_run_" + suffix
	bootstrapPassword := randomPassword(t)
	migrationPassword := randomPassword(t)
	runtimePassword := randomPassword(t)
	if _, err := adminPool.Exec(ctx, `CREATE ROLE `+quoteIdentifier(bootstrapRole)+` LOGIN PASSWORD `+quoteLiteral(bootstrapPassword)+
		` CREATEROLE NOSUPERUSER NOCREATEDB NOBYPASSRLS NOINHERIT`); err != nil {
		adminPool.Close()
		t.Skipf("non-superuser role creation unavailable: %v", err)
	}
	if _, err := adminPool.Exec(ctx, `CREATE DATABASE `+quoteIdentifier(databaseName)+` OWNER `+quoteIdentifier(bootstrapRole)); err != nil {
		_, _ = adminPool.Exec(ctx, `DROP ROLE IF EXISTS `+quoteIdentifier(bootstrapRole))
		adminPool.Close()
		t.Skipf("non-superuser database creation unavailable: %v", err)
	}
	t.Cleanup(func() {
		cleanupCtx, cleanupCancel := context.WithTimeout(context.Background(), 60*time.Second)
		defer cleanupCancel()
		_, _ = adminPool.Exec(cleanupCtx, `DROP DATABASE IF EXISTS `+quoteIdentifier(databaseName)+` WITH (FORCE)`)
		for _, role := range []string{migrationRole, runtimeRole, bootstrapRole} {
			_, _ = adminPool.Exec(cleanupCtx, `DROP ROLE IF EXISTS `+quoteIdentifier(role))
		}
		adminPool.Close()
	})

	bootstrapURL := replaceUserPassword(t, replaceDatabaseURL(t, adminURL, databaseName), bootstrapRole, bootstrapPassword)
	bootstrapPool, err := pgxpool.New(ctx, bootstrapURL)
	if err != nil {
		t.Fatalf("connect non-superuser bootstrap database: %v", err)
	}
	defer bootstrapPool.Close()
	if _, err := bootstrapPool.Exec(ctx, `CREATE TABLE public.atlas_records (
id bigint GENERATED BY DEFAULT AS IDENTITY PRIMARY KEY,
name text NOT NULL
)`); err != nil {
		t.Fatalf("create non-superuser-owned table: %v", err)
	}
	if _, err := bootstrapPool.Exec(ctx, `INSERT INTO public.atlas_records (name) VALUES ('bootstrap-owned')`); err != nil {
		t.Fatalf("insert non-superuser-owned data: %v", err)
	}
	if err := Provision(ctx, bootstrapPool, ProvisionOptions{
		Mode:              ProvisionUpgrade,
		BootstrapRole:     bootstrapRole,
		MigrationRole:     migrationRole,
		RuntimeRole:       runtimeRole,
		MigrationPassword: migrationPassword,
		RuntimePassword:   runtimePassword,
		DatabaseName:      databaseName,
	}); err != nil {
		t.Fatalf("non-superuser Provision() error = %v", err)
	}

	var tableOwner string
	if err := bootstrapPool.QueryRow(ctx, `SELECT pg_get_userbyid(c.relowner)
FROM pg_class c JOIN pg_namespace n ON n.oid = c.relnamespace
WHERE n.nspname = 'public' AND c.relname = 'atlas_records'`).Scan(&tableOwner); err != nil {
		t.Fatalf("inspect non-superuser table owner: %v", err)
	}
	if tableOwner != migrationRole {
		t.Fatalf("non-superuser table owner = %q, want %q", tableOwner, migrationRole)
	}
	var sequenceOwner string
	if err := bootstrapPool.QueryRow(ctx, `SELECT pg_get_userbyid(c.relowner)
FROM pg_class c JOIN pg_namespace n ON n.oid = c.relnamespace
WHERE n.nspname = 'public' AND c.relkind = 'S' AND c.relname = 'atlas_records_id_seq'`).Scan(&sequenceOwner); err != nil {
		t.Fatalf("inspect non-superuser sequence owner: %v", err)
	}
	if sequenceOwner != migrationRole {
		t.Fatalf("non-superuser sequence owner = %q, want %q", sequenceOwner, migrationRole)
	}
	var canSet bool
	if err := bootstrapPool.QueryRow(ctx, `SELECT pg_has_role($1, $2, 'SET')`, bootstrapRole, migrationRole).Scan(&canSet); err != nil {
		t.Fatalf("inspect bootstrap SET membership: %v", err)
	}
	if canSet {
		t.Fatal("bootstrap retained SET access to the migration role")
	}

	migrationURL := replaceUserPassword(t, replaceDatabaseURL(t, adminURL, databaseName), migrationRole, migrationPassword)
	migrationPool, err := pgxpool.New(ctx, migrationURL)
	if err != nil {
		t.Fatalf("connect non-superuser migration database: %v", err)
	}
	defer migrationPool.Close()
	if err := VerifyMigrationPrivileges(ctx, migrationPool, MigrationPrivilegeOptions{Role: migrationRole, Database: databaseName}); err != nil {
		t.Fatalf("VerifyMigrationPrivileges() after non-superuser provisioning error = %v", err)
	}
	var records int
	if err := migrationPool.QueryRow(ctx, `SELECT count(*) FROM public.atlas_records`).Scan(&records); err != nil {
		t.Fatalf("count non-superuser data as migration role: %v", err)
	}
	if records != 1 {
		t.Fatalf("non-superuser record count = %d, want 1", records)
	}
}

func TestProvisionFailsSafelyWhenBootstrapCannotAssumeLegacyOwner(t *testing.T) {
	adminURL := os.Getenv("ATLAS_TEST_ADMIN_DATABASE_URL")
	if adminURL == "" {
		adminURL = os.Getenv("DATABASE_URL")
	}
	if adminURL == "" {
		t.Skip("DATABASE_URL is not set; PostgreSQL privilege integration test skipped")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	adminPool, err := pgxpool.New(ctx, adminURL)
	if err != nil {
		t.Fatalf("connect safe-failure test admin database: %v", err)
	}
	suffix := randomSuffix(t)
	databaseName := "atlas_safe_" + suffix
	bootstrapRole := "atlas_safe_boot_" + suffix
	legacyRole := "atlas_safe_legacy_" + suffix
	migrationRole := "atlas_safe_mig_" + suffix
	runtimeRole := "atlas_safe_run_" + suffix
	bootstrapPassword := randomPassword(t)
	migrationPassword := randomPassword(t)
	runtimePassword := randomPassword(t)
	if _, err := adminPool.Exec(ctx, `CREATE ROLE `+quoteIdentifier(bootstrapRole)+` LOGIN PASSWORD `+quoteLiteral(bootstrapPassword)+
		` CREATEROLE NOSUPERUSER NOCREATEDB NOBYPASSRLS NOINHERIT`); err != nil {
		adminPool.Close()
		t.Skipf("safe-failure bootstrap role creation unavailable: %v", err)
	}
	if _, err := adminPool.Exec(ctx, `CREATE ROLE `+quoteIdentifier(legacyRole)+` LOGIN`); err != nil {
		adminPool.Close()
		t.Skipf("safe-failure legacy role creation unavailable: %v", err)
	}
	if _, err := adminPool.Exec(ctx, `CREATE DATABASE `+quoteIdentifier(databaseName)+` OWNER `+quoteIdentifier(bootstrapRole)); err != nil {
		adminPool.Close()
		t.Skipf("safe-failure database creation unavailable: %v", err)
	}
	t.Cleanup(func() {
		cleanupCtx, cleanupCancel := context.WithTimeout(context.Background(), 60*time.Second)
		defer cleanupCancel()
		_, _ = adminPool.Exec(cleanupCtx, `DROP DATABASE IF EXISTS `+quoteIdentifier(databaseName)+` WITH (FORCE)`)
		for _, role := range []string{migrationRole, runtimeRole, legacyRole, bootstrapRole} {
			_, _ = adminPool.Exec(cleanupCtx, `DROP ROLE IF EXISTS `+quoteIdentifier(role))
		}
		adminPool.Close()
	})

	databaseAdminURL := replaceDatabaseURL(t, adminURL, databaseName)
	databasePool, err := pgxpool.New(ctx, databaseAdminURL)
	if err != nil {
		t.Fatalf("connect safe-failure test database: %v", err)
	}
	defer databasePool.Close()
	if _, err := databasePool.Exec(ctx, `CREATE TABLE public.atlas_records (id bigint GENERATED BY DEFAULT AS IDENTITY PRIMARY KEY, name text NOT NULL)`); err != nil {
		t.Fatalf("create safe-failure table: %v", err)
	}
	if _, err := databasePool.Exec(ctx, `ALTER TABLE public.atlas_records OWNER TO `+quoteIdentifier(legacyRole)); err != nil {
		t.Fatalf("assign safe-failure table owner: %v", err)
	}
	if _, err := databasePool.Exec(ctx, `INSERT INTO public.atlas_records (name) VALUES ('preserved')`); err != nil {
		t.Fatalf("insert safe-failure data: %v", err)
	}

	bootstrapURL := replaceUserPassword(t, databaseAdminURL, bootstrapRole, bootstrapPassword)
	bootstrapPool, err := pgxpool.New(ctx, bootstrapURL)
	if err != nil {
		t.Fatalf("connect safe-failure bootstrap database: %v", err)
	}
	defer bootstrapPool.Close()
	err = Provision(ctx, bootstrapPool, ProvisionOptions{
		Mode:              ProvisionUpgrade,
		BootstrapRole:     bootstrapRole,
		MigrationRole:     migrationRole,
		RuntimeRole:       runtimeRole,
		MigrationPassword: migrationPassword,
		RuntimePassword:   runtimePassword,
		DatabaseName:      databaseName,
	})
	if err == nil || !strings.Contains(err.Error(), "cannot assume current owner") {
		t.Fatalf("Provision() error = %v, want safe ownership-authority error", err)
	}
	var owner string
	if err := databasePool.QueryRow(ctx, `SELECT pg_get_userbyid(c.relowner)
FROM pg_class c JOIN pg_namespace n ON n.oid = c.relnamespace
WHERE n.nspname = 'public' AND c.relname = 'atlas_records'`).Scan(&owner); err != nil {
		t.Fatalf("inspect owner after safe failure: %v", err)
	}
	if owner != legacyRole {
		t.Fatalf("owner changed to %q after failed provisioning, want %q", owner, legacyRole)
	}
	var records int
	if err := databasePool.QueryRow(ctx, `SELECT count(*) FROM public.atlas_records`).Scan(&records); err != nil {
		t.Fatalf("count data after safe failure: %v", err)
	}
	if records != 1 {
		t.Fatalf("record count after safe failure = %d, want 1", records)
	}
	var created int
	if err := adminPool.QueryRow(ctx, `SELECT count(*) FROM pg_roles WHERE rolname = ANY($1)`, []string{migrationRole, runtimeRole}).Scan(&created); err != nil {
		t.Fatalf("inspect roles after safe failure: %v", err)
	}
	if created != 0 {
		t.Fatalf("safe failure created %d roles", created)
	}
}

func TestProvisionUpgradeTransfersOwnershipWithoutDataLoss(t *testing.T) {
	db := newProvisionTestDatabase(t)
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	admin, err := pgxpool.New(ctx, db.databaseURL)
	if err != nil {
		t.Fatalf("connect admin database: %v", err)
	}
	defer admin.Close()
	if _, err := Migrate(ctx, admin, DefaultMigrationOptions()); err != nil {
		t.Fatalf("admin Migrate() error = %v", err)
	}
	if _, err := admin.Exec(ctx, `INSERT INTO atlas_records (name, email) VALUES ('legacy', 'legacy@example.test')`); err != nil {
		t.Fatalf("insert legacy record: %v", err)
	}
	before := catalogSnapshot(t, admin)
	db.provision(t, ProvisionUpgrade, db.migPass, db.runPass)
	db.migrate(t)
	db.verifyRuntime(t)
	after := catalogSnapshot(t, admin)
	compareCatalogSnapshots(t, before, after)
}

func TestProvisionUpgradePreservesExistingPasswords(t *testing.T) {
	db := newProvisionTestDatabase(t)
	db.provision(t, ProvisionUpgrade, db.migPass, db.runPass)
	db.migrate(t)

	db.provision(t, ProvisionUpgrade, "different-migration-password", "different-runtime-password")
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	pool, err := pgxpool.New(ctx, db.migrationURL())
	if err != nil {
		t.Fatalf("existing migration password no longer works: %v", err)
	}
	pool.Close()
	pool, err = pgxpool.New(ctx, db.runtimeURL())
	if err != nil {
		t.Fatalf("existing runtime password no longer works: %v", err)
	}
	pool.Close()
}

func TestProvisionUpgradeRestoresRoleAttributes(t *testing.T) {
	db := newProvisionTestDatabase(t)
	db.provision(t, ProvisionFresh, db.migPass, db.runPass)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if _, err := db.adminPool.Exec(ctx, `ALTER ROLE `+pgx.Identifier{db.migration}.Sanitize()+` NOLOGIN INHERIT CREATEDB`); err != nil {
		t.Fatalf("make migration role unsafe: %v", err)
	}

	db.provision(t, ProvisionUpgrade, db.migPass, db.runPass)
	for _, role := range []string{db.migration, db.runtime} {
		var login, inherit, createdb, createrole, bypassRLS bool
		if err := db.adminPool.QueryRow(ctx, `SELECT rolcanlogin, rolinherit, rolcreatedb, rolcreaterole, rolbypassrls
			FROM pg_roles WHERE rolname = $1`, role).Scan(&login, &inherit, &createdb, &createrole, &bypassRLS); err != nil {
			t.Fatalf("inspect role %q: %v", role, err)
		}
		if !login || inherit || createdb || createrole || bypassRLS {
			t.Fatalf("role %q attributes = login:%t inherit:%t createdb:%t createrole:%t bypassrls:%t", role, login, inherit, createdb, createrole, bypassRLS)
		}
	}
	pool, err := pgxpool.New(ctx, db.migrationURL())
	if err != nil {
		t.Fatalf("migration role cannot log in after provisioning: %v", err)
	}
	pool.Close()
}

func TestRuntimeNegativePrivileges(t *testing.T) {
	db := newProvisionTestDatabase(t)
	db.provision(t, ProvisionFresh, db.migPass, db.runPass)
	db.migrate(t)

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	pool, err := pgxpool.New(ctx, db.runtimeURL())
	if err != nil {
		t.Fatalf("connect runtime database: %v", err)
	}
	defer pool.Close()
	for _, statement := range []string{
		`CREATE TABLE forbidden_table (id integer)`,
		`ALTER TABLE atlas_records ADD COLUMN forbidden_column integer`,
		`DROP TABLE atlas_records`,
		`CREATE SEQUENCE forbidden_sequence`,
		`INSERT INTO atlas_schema_migrations (version) VALUES (99)`,
		`UPDATE atlas_schema_migrations SET version = 99`,
		`DELETE FROM atlas_schema_migrations`,
		`TRUNCATE atlas_schema_migrations`,
		`SET ROLE ` + pgx.Identifier{db.migration}.Sanitize(),
	} {
		if _, err := pool.Exec(ctx, statement); err == nil {
			t.Fatalf("runtime unexpectedly executed %q", statement)
		}
	}
	var allowed bool
	if err := pool.QueryRow(ctx, `SELECT has_table_privilege(current_user, 'public.atlas_schema_migrations', 'SELECT')`).Scan(&allowed); err != nil || !allowed {
		t.Fatalf("runtime ledger SELECT = %t, error = %v", allowed, err)
	}
}

func TestRuntimePrivilegeDriftDetectionAndRepair(t *testing.T) {
	db := newProvisionTestDatabase(t)
	db.provision(t, ProvisionFresh, db.migPass, db.runPass)
	db.migrate(t)

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	admin, err := pgxpool.New(ctx, db.databaseURL)
	if err != nil {
		t.Fatalf("connect admin database: %v", err)
	}
	defer admin.Close()
	if _, err := admin.Exec(ctx, `REVOKE INSERT ON public.atlas_records FROM `+pgx.Identifier{db.runtime}.Sanitize()); err != nil {
		t.Fatalf("revoke runtime insert: %v", err)
	}
	runtimePool, err := pgxpool.New(ctx, db.runtimeURL())
	if err != nil {
		t.Fatalf("connect runtime database: %v", err)
	}
	defer runtimePool.Close()
	err = VerifyRuntimePrivileges(ctx, runtimePool, RuntimePrivilegeOptions{
		Role: db.runtime, Database: db.databaseName, MigrationRole: db.migration, BootstrapRole: db.adminRole,
	})
	if !errors.Is(err, ErrRuntimePrivilegesInsufficient) {
		t.Fatalf("missing privilege error = %v, want ErrRuntimePrivilegesInsufficient", err)
	}
	migrationPool, err := pgxpool.New(ctx, db.migrationURL())
	if err != nil {
		t.Fatalf("connect migration database: %v", err)
	}
	defer migrationPool.Close()
	if err := ReconcileRuntimePrivileges(ctx, migrationPool, db.runtime); err != nil {
		t.Fatalf("ReconcileRuntimePrivileges() error = %v", err)
	}
	if _, err := admin.Exec(ctx, `GRANT DELETE ON public.atlas_api_keys TO `+pgx.Identifier{db.runtime}.Sanitize()); err != nil {
		t.Fatalf("grant excessive delete: %v", err)
	}
	err = VerifyRuntimePrivileges(ctx, runtimePool, RuntimePrivilegeOptions{
		Role: db.runtime, Database: db.databaseName, MigrationRole: db.migration, BootstrapRole: db.adminRole,
	})
	if !errors.Is(err, ErrRuntimePrivilegesExcessive) {
		t.Fatalf("excessive privilege error = %v, want ErrRuntimePrivilegesExcessive", err)
	}
	if err := ReconcileRuntimePrivileges(ctx, migrationPool, db.runtime); err != nil {
		t.Fatalf("ReconcileRuntimePrivileges() after excess error = %v", err)
	}
	if err := VerifyRuntimePrivileges(ctx, runtimePool, RuntimePrivilegeOptions{
		Role: db.runtime, Database: db.databaseName, MigrationRole: db.migration, BootstrapRole: db.adminRole,
	}); err != nil {
		t.Fatalf("VerifyRuntimePrivileges() after repair error = %v", err)
	}
}

func TestPUBLICDatabasePrivilegesAreEffectiveAndChecked(t *testing.T) {
	db := newProvisionTestDatabase(t)
	db.provision(t, ProvisionFresh, db.migPass, db.runPass)
	db.migrate(t)

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	admin, err := pgxpool.New(ctx, db.databaseURL)
	if err != nil {
		t.Fatalf("connect admin database: %v", err)
	}
	defer admin.Close()
	if _, err := admin.Exec(ctx, `GRANT TEMPORARY ON DATABASE `+pgx.Identifier{db.databaseName}.Sanitize()+` TO PUBLIC`); err != nil {
		t.Fatalf("grant PUBLIC TEMP: %v", err)
	}
	runtimePool, err := pgxpool.New(ctx, db.runtimeURL())
	if err != nil {
		t.Fatalf("connect runtime database: %v", err)
	}
	defer runtimePool.Close()
	err = VerifyRuntimePrivileges(ctx, runtimePool, RuntimePrivilegeOptions{
		Role: db.runtime, Database: db.databaseName, MigrationRole: db.migration, BootstrapRole: db.adminRole,
	})
	if !errors.Is(err, ErrRuntimePrivilegesExcessive) {
		t.Fatalf("PUBLIC TEMP error = %v, want ErrRuntimePrivilegesExcessive", err)
	}
	if _, err := admin.Exec(ctx, `REVOKE TEMPORARY ON DATABASE `+pgx.Identifier{db.databaseName}.Sanitize()+` FROM PUBLIC`); err != nil {
		t.Fatalf("revoke PUBLIC TEMP: %v", err)
	}
	if err := VerifyRuntimePrivileges(ctx, runtimePool, RuntimePrivilegeOptions{
		Role: db.runtime, Database: db.databaseName, MigrationRole: db.migration, BootstrapRole: db.adminRole,
	}); err != nil {
		t.Fatalf("VerifyRuntimePrivileges() after PUBLIC revoke error = %v", err)
	}
}

func TestProvisionPreservesPublicSchemaUsageForUnrelatedRole(t *testing.T) {
	db := newProvisionTestDatabase(t)
	db.provision(t, ProvisionFresh, db.migPass, db.runPass)
	db.migrate(t)

	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	unrelatedRole := "atlas_unrelated_" + randomSuffix(t)
	unrelatedPassword := randomPassword(t)
	if _, err := db.adminPool.Exec(ctx, `CREATE ROLE `+quoteIdentifier(unrelatedRole)+` LOGIN PASSWORD `+quoteLiteral(unrelatedPassword)); err != nil {
		t.Fatalf("create unrelated role: %v", err)
	}
	t.Cleanup(func() {
		cleanupCtx, cleanupCancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cleanupCancel()
		_, _ = db.adminPool.Exec(cleanupCtx, `DROP ROLE IF EXISTS `+quoteIdentifier(unrelatedRole))
	})
	databaseAdmin, err := pgxpool.New(ctx, db.databaseURL)
	if err != nil {
		t.Fatalf("connect database admin for PUBLIC table grant: %v", err)
	}
	defer databaseAdmin.Close()
	if _, err := databaseAdmin.Exec(ctx, `GRANT SELECT ON public.atlas_records TO PUBLIC`); err != nil {
		t.Fatalf("grant PUBLIC table SELECT: %v", err)
	}
	unrelatedPool, err := pgxpool.New(ctx, replaceUserPassword(t, db.databaseURL, unrelatedRole, unrelatedPassword))
	if err != nil {
		t.Fatalf("connect unrelated role: %v", err)
	}
	defer unrelatedPool.Close()
	if _, err := unrelatedPool.Exec(ctx, `SELECT count(*) FROM public.atlas_records`); err != nil {
		t.Fatalf("unrelated role cannot use PUBLIC schema USAGE before provisioning: %v", err)
	}

	db.provision(t, ProvisionUpgrade, db.migPass, db.runPass)
	var usage, create bool
	if err := databaseAdmin.QueryRow(ctx, `SELECT has_schema_privilege($1, 'public', 'USAGE'), has_schema_privilege($1, 'public', 'CREATE')`, unrelatedRole).Scan(&usage, &create); err != nil {
		t.Fatalf("inspect unrelated PUBLIC schema privileges: %v", err)
	}
	if !usage || create {
		t.Fatalf("unrelated PUBLIC schema privileges = usage:%t create:%t, want usage:true create:false", usage, create)
	}
	if _, err := unrelatedPool.Exec(ctx, `SELECT count(*) FROM public.atlas_records`); err != nil {
		t.Fatalf("unrelated role lost PUBLIC schema USAGE after provisioning: %v", err)
	}
	for _, role := range []string{db.migration, db.runtime} {
		var roleUsage, explicitUsage bool
		if err := databaseAdmin.QueryRow(ctx, `SELECT has_schema_privilege($1, 'public', 'USAGE'), EXISTS (
			SELECT 1 FROM pg_namespace n, aclexplode(n.nspacl) acl
			JOIN pg_roles grantee ON grantee.oid = acl.grantee
			WHERE n.nspname = 'public' AND grantee.rolname = $1 AND acl.privilege_type = 'USAGE')`, role).Scan(&roleUsage, &explicitUsage); err != nil {
			t.Fatalf("inspect %s schema USAGE: %v", role, err)
		}
		if !roleUsage || !explicitUsage {
			t.Fatalf("%s schema USAGE = effective:%t explicit:%t, want both true", role, roleUsage, explicitUsage)
		}
	}
	runtimePool, err := pgxpool.New(ctx, db.runtimeURL())
	if err != nil {
		t.Fatalf("connect runtime after provisioning: %v", err)
	}
	defer runtimePool.Close()
	if _, err := runtimePool.Exec(ctx, `CREATE TABLE public.runtime_public_schema_probe (id integer)`); err == nil {
		t.Fatal("runtime created a table in public after provisioning")
	}
}

func TestFutureTableRequiresExplicitRuntimeGrant(t *testing.T) {
	db := newProvisionTestDatabase(t)
	db.provision(t, ProvisionFresh, db.migPass, db.runPass)
	db.migrate(t)

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	migrationPool, err := pgxpool.New(ctx, db.migrationURL())
	if err != nil {
		t.Fatalf("connect migration database: %v", err)
	}
	defer migrationPool.Close()
	if _, err := migrationPool.Exec(ctx, `CREATE TABLE atlas_future_probe (id bigint GENERATED BY DEFAULT AS IDENTITY PRIMARY KEY, name text NOT NULL)`); err != nil {
		t.Fatalf("create future table: %v", err)
	}
	runtimePool, err := pgxpool.New(ctx, db.runtimeURL())
	if err != nil {
		t.Fatalf("connect runtime database: %v", err)
	}
	defer runtimePool.Close()
	if _, err := runtimePool.Exec(ctx, `INSERT INTO atlas_future_probe (name) VALUES ('blocked')`); err == nil {
		t.Fatal("runtime inserted into a future table without an explicit grant")
	}
	if _, err := migrationPool.Exec(ctx, `GRANT SELECT, INSERT, UPDATE, DELETE ON TABLE public.atlas_future_probe TO `+pgx.Identifier{db.runtime}.Sanitize()); err != nil {
		t.Fatalf("grant future table: %v", err)
	}
	if _, err := migrationPool.Exec(ctx, `GRANT USAGE ON SEQUENCE public.atlas_future_probe_id_seq TO `+pgx.Identifier{db.runtime}.Sanitize()); err != nil {
		t.Fatalf("grant future sequence: %v", err)
	}
	if _, err := runtimePool.Exec(ctx, `INSERT INTO atlas_future_probe (name) VALUES ('allowed')`); err != nil {
		t.Fatalf("runtime insert after explicit grants error = %v", err)
	}
}

func TestApplicationSequencesAreDiscoveredFromCatalogs(t *testing.T) {
	db := newProvisionTestDatabase(t)
	db.provision(t, ProvisionFresh, db.migPass, db.runPass)
	db.migrate(t)

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	pool, err := pgxpool.New(ctx, db.migrationURL())
	if err != nil {
		t.Fatalf("connect migration database: %v", err)
	}
	defer pool.Close()
	discovered, err := applicationSequences(ctx, pool, "public", applicationTableNames())
	if err != nil {
		t.Fatalf("applicationSequences() error = %v", err)
	}
	rows, err := pool.Query(ctx, `SELECT c.relname
		FROM pg_class c JOIN pg_namespace n ON n.oid = c.relnamespace
		WHERE n.nspname = 'public' AND c.relkind = 'S' AND c.relname LIKE 'atlas\_%' ESCAPE '\'
		ORDER BY c.relname`)
	if err != nil {
		t.Fatalf("query catalog sequences: %v", err)
	}
	defer rows.Close()
	var expected []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			t.Fatalf("scan catalog sequence: %v", err)
		}
		expected = append(expected, name)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("query catalog sequences: %v", err)
	}
	if strings.Join(discovered, ",") != strings.Join(expected, ",") {
		t.Fatalf("discovered sequences = %v, catalog sequences = %v", discovered, expected)
	}
}

func TestMigrationURLDoesNotFallBackToRuntimeURL(t *testing.T) {
	db := newProvisionTestDatabase(t)
	db.provision(t, ProvisionFresh, db.migPass, db.runPass)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	pool, err := pgxpool.New(ctx, db.runtimeURL())
	if err != nil {
		t.Fatalf("connect runtime database: %v", err)
	}
	defer pool.Close()
	err = VerifyMigrationPrivileges(ctx, pool, MigrationPrivilegeOptions{Role: db.migration, Database: db.databaseName})
	if !errors.Is(err, ErrMigrationPrivilegesInsufficient) {
		t.Fatalf("migration verification with runtime URL error = %v, want ErrMigrationPrivilegesInsufficient", err)
	}
}

type catalogSnapshotData struct {
	objects map[string]catalogObject
	records int
	ledger  map[int64]string
}

type catalogObject struct {
	oid         uint32
	relfilenode uint32
	owner       string
}

func catalogSnapshot(t *testing.T, pool *pgxpool.Pool) catalogSnapshotData {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	snapshot := catalogSnapshotData{objects: map[string]catalogObject{}, ledger: map[int64]string{}}
	rows, err := pool.Query(ctx, `SELECT c.oid::bigint, c.relfilenode::bigint, pg_get_userbyid(c.relowner)
		FROM pg_class c JOIN pg_namespace n ON n.oid = c.relnamespace
		WHERE n.nspname = 'public' AND c.relkind IN ('r', 'S')`)
	if err != nil {
		t.Fatalf("snapshot catalog: %v", err)
	}
	for rows.Next() {
		var name string
		var oid, relfilenode int64
		var owner string
		if err := rows.Scan(&oid, &relfilenode, &owner); err != nil {
			rows.Close()
			t.Fatalf("scan catalog snapshot: %v", err)
		}
		// Use oid as the stable key; names are checked separately by the query.
		name = fmt.Sprintf("%d", oid)
		snapshot.objects[name] = catalogObject{oid: uint32(oid), relfilenode: uint32(relfilenode), owner: owner}
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		t.Fatalf("snapshot catalog: %v", err)
	}
	rows.Close()
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM atlas_records`).Scan(&snapshot.records); err != nil {
		t.Fatalf("snapshot records: %v", err)
	}
	rows, err = pool.Query(ctx, `SELECT version, applied_at::text FROM atlas_schema_migrations ORDER BY version`)
	if err != nil {
		t.Fatalf("snapshot ledger: %v", err)
	}
	for rows.Next() {
		var version int64
		var applied string
		if err := rows.Scan(&version, &applied); err != nil {
			rows.Close()
			t.Fatalf("scan ledger snapshot: %v", err)
		}
		snapshot.ledger[version] = applied
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		t.Fatalf("snapshot ledger: %v", err)
	}
	return snapshot
}

func compareCatalogSnapshots(t *testing.T, before, after catalogSnapshotData) {
	t.Helper()
	if before.records != after.records {
		t.Fatalf("record count changed from %d to %d", before.records, after.records)
	}
	for key, old := range before.objects {
		newValue, ok := after.objects[key]
		if !ok {
			t.Fatalf("object OID %s disappeared", key)
		}
		if old.relfilenode != newValue.relfilenode {
			t.Fatalf("object OID %s relfilenode changed from %d to %d", key, old.relfilenode, newValue.relfilenode)
		}
	}
	if len(before.ledger) != len(after.ledger) {
		t.Fatalf("ledger row count changed from %d to %d", len(before.ledger), len(after.ledger))
	}
	for version, applied := range before.ledger {
		if after.ledger[version] != applied {
			t.Fatalf("ledger version %d changed", version)
		}
	}
}

func replaceDatabaseURL(t *testing.T, raw, database string) string {
	t.Helper()
	parsed, err := url.Parse(raw)
	if err != nil {
		t.Fatalf("parse test database URL: %v", err)
	}
	parsed.Path = "/" + database
	return parsed.String()
}

func replaceUserPassword(t *testing.T, raw, user, password string) string {
	if t != nil {
		t.Helper()
	}
	parsed, err := url.Parse(raw)
	if err != nil {
		if t != nil {
			t.Fatalf("parse test database URL: %v", err)
		}
		panic(err)
	}
	parsed.User = url.UserPassword(user, password)
	return parsed.String()
}

func randomSuffix(t *testing.T) string {
	t.Helper()
	var bytes [6]byte
	if _, err := rand.Read(bytes[:]); err != nil {
		t.Fatalf("generate test suffix: %v", err)
	}
	return strings.ToLower(hex.EncodeToString(bytes[:]))
}

func randomPassword(t *testing.T) string {
	t.Helper()
	var bytes [18]byte
	if _, err := rand.Read(bytes[:]); err != nil {
		t.Fatalf("generate test password: %v", err)
	}
	return hex.EncodeToString(bytes[:])
}

func TestMaintenanceRoleCanOnlyRunWebhookRetention(t *testing.T) {
	db := newProvisionTestDatabase(t)
	db.provision(t, ProvisionFresh, db.migPass, db.runPass)
	db.migrate(t)
	db.verifyMaintenance(t)

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	databasePool, err := pgxpool.New(ctx, db.databaseURL)
	if err != nil {
		t.Fatalf("connect retention test database: %v", err)
	}
	defer databasePool.Close()
	var endpointID int64
	if err := databasePool.QueryRow(ctx, `INSERT INTO atlas_webhook_endpoints (name, url, secret, event_types)
VALUES ('maintenance', 'https://example.test/maintenance', 'secret', ARRAY['record.created']) RETURNING id`).Scan(&endpointID); err != nil {
		t.Fatalf("insert maintenance endpoint: %v", err)
	}
	if _, err := databasePool.Exec(ctx, `INSERT INTO atlas_webhook_deliveries
(endpoint_id, event_id, event_type, payload, status, delivered_at, updated_at)
VALUES ($1, 'maintenance-old', 'record.created', '{}'::jsonb, 'succeeded', now() - interval '91 days', now() - interval '91 days')`, endpointID); err != nil {
		t.Fatalf("insert maintenance delivery: %v", err)
	}

	maintenancePool, err := pgxpool.New(ctx, db.maintenanceURL())
	if err != nil {
		t.Fatalf("connect maintenance database: %v", err)
	}
	defer maintenancePool.Close()
	if err := VerifyMaintenancePrivileges(ctx, maintenancePool, MaintenancePrivilegeOptions{Role: db.maintenance, Database: db.databaseName}); err != nil {
		t.Fatalf("VerifyMaintenancePrivileges() error = %v", err)
	}
	result, err := CleanupWebhookDeliveries(ctx, maintenancePool, DefaultWebhookRetentionOptions())
	if err != nil || result.SucceededDeleted != 1 {
		t.Fatalf("maintenance cleanup = %+v, error = %v, want one deletion", result, err)
	}
	var count int
	if err := maintenancePool.QueryRow(ctx, `SELECT count(*) FROM atlas_schema_migrations`).Scan(&count); err != nil {
		t.Fatalf("maintenance ledger read error = %v", err)
	}

	for _, tc := range []struct {
		name string
		sql  string
	}{
		{name: "insert record", sql: `INSERT INTO atlas_records (name, email) VALUES ('maintenance', 'maintenance@example.test')`},
		{name: "delete record", sql: `DELETE FROM atlas_records`},
		{name: "update delivery", sql: `UPDATE atlas_webhook_deliveries SET status = 'pending'`},
		{name: "delete ledger", sql: `DELETE FROM atlas_schema_migrations`},
		{name: "create table", sql: `CREATE TABLE maintenance_should_not_create (id integer)`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := maintenancePool.Exec(ctx, tc.sql); err == nil {
				t.Fatalf("maintenance role unexpectedly succeeded: %s", tc.name)
			}
		})
	}
}

func TestRuntimeRoleCannotDeleteWebhookDeliveries(t *testing.T) {
	db := newProvisionTestDatabase(t)
	db.provision(t, ProvisionFresh, db.migPass, db.runPass)
	db.migrate(t)

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	runtimePool, err := pgxpool.New(ctx, db.runtimeURL())
	if err != nil {
		t.Fatalf("connect runtime database: %v", err)
	}
	defer runtimePool.Close()
	if _, err := runtimePool.Exec(ctx, `DELETE FROM atlas_webhook_deliveries`); err == nil {
		t.Fatal("runtime role unexpectedly has DELETE on webhook deliveries")
	}
	var allowed bool
	if err := runtimePool.QueryRow(ctx, `SELECT has_table_privilege(current_user, 'atlas_webhook_deliveries', 'DELETE')`).Scan(&allowed); err != nil {
		t.Fatalf("inspect runtime delivery DELETE: %v", err)
	}
	if allowed {
		t.Fatal("runtime role has DELETE on webhook deliveries")
	}
}

func TestMaintenancePrivilegeVerificationRejectsUnrelatedGrants(t *testing.T) {
	db := newProvisionTestDatabase(t)
	db.provision(t, ProvisionFresh, db.migPass, db.runPass)
	db.migrate(t)

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	databasePool, err := pgxpool.New(ctx, db.databaseURL)
	if err != nil {
		t.Fatalf("connect privilege test database: %v", err)
	}
	defer databasePool.Close()
	if _, err := databasePool.Exec(ctx, `GRANT DELETE ON atlas_records TO `+quoteIdentifier(db.maintenance)); err != nil {
		t.Fatalf("grant unrelated maintenance privilege: %v", err)
	}
	maintenancePool, err := pgxpool.New(ctx, db.maintenanceURL())
	if err != nil {
		t.Fatalf("connect maintenance database: %v", err)
	}
	defer maintenancePool.Close()
	err = VerifyMaintenancePrivileges(ctx, maintenancePool, MaintenancePrivilegeOptions{Role: db.maintenance, Database: db.databaseName})
	if !errors.Is(err, ErrMaintenancePrivilegesExcessive) {
		t.Fatalf("VerifyMaintenancePrivileges() error = %v, want ErrMaintenancePrivilegesExcessive", err)
	}
	if err := ReconcileMaintenancePrivileges(ctx, databasePool, db.maintenance); err != nil {
		t.Fatalf("ReconcileMaintenancePrivileges() after unrelated grant error = %v", err)
	}
	if err := VerifyMaintenancePrivileges(ctx, maintenancePool, MaintenancePrivilegeOptions{Role: db.maintenance, Database: db.databaseName}); err != nil {
		t.Fatalf("VerifyMaintenancePrivileges() after reconcile error = %v", err)
	}

	if _, err := databasePool.Exec(ctx, `CREATE TABLE maintenance_operator_table (id integer PRIMARY KEY)`); err != nil {
		t.Fatalf("create operator-owned table: %v", err)
	}
	migrationPool, err := pgxpool.New(ctx, db.migrationURL())
	if err != nil {
		t.Fatalf("connect migration database for operator-table reconcile: %v", err)
	}
	defer migrationPool.Close()
	if err := ReconcileMaintenancePrivileges(ctx, migrationPool, db.maintenance); err != nil {
		t.Fatalf("ReconcileMaintenancePrivileges() with operator-owned table error = %v", err)
	}
}

func TestMaintenancePrivilegeVerificationRejectsAllRelationKindsAndSchemas(t *testing.T) {
	cases := []struct {
		name  string
		setup []string
		grant string
	}{
		{
			name:  "view",
			setup: []string{`CREATE VIEW maintenance_unrelated_view AS SELECT id FROM atlas_records`},
			grant: `GRANT SELECT ON maintenance_unrelated_view TO %s`,
		},
		{
			name:  "public view",
			setup: []string{`CREATE VIEW maintenance_unrelated_view AS SELECT id FROM atlas_records`},
			grant: `GRANT SELECT ON maintenance_unrelated_view TO PUBLIC`,
		},
		{
			name:  "partitioned table",
			setup: []string{`CREATE TABLE maintenance_unrelated_partitioned (id integer) PARTITION BY RANGE (id)`},
			grant: `GRANT SELECT ON maintenance_unrelated_partitioned TO %s`,
		},
		{
			name:  "materialized view",
			setup: []string{`CREATE MATERIALIZED VIEW maintenance_unrelated_matview AS SELECT id FROM atlas_records WITH NO DATA`},
			grant: `GRANT SELECT ON maintenance_unrelated_matview TO %s`,
		},
		{
			name: "table in another schema",
			setup: []string{
				`CREATE SCHEMA maintenance_other_schema`,
				`CREATE TABLE maintenance_other_schema.unrelated (id integer)`,
			},
			grant: `GRANT SELECT ON maintenance_other_schema.unrelated TO %s`,
		},
		{
			name: "sequence in another schema",
			setup: []string{
				`CREATE SCHEMA maintenance_other_schema`,
				`CREATE SEQUENCE maintenance_other_schema.unrelated_sequence`,
			},
			grant: `GRANT USAGE ON SEQUENCE maintenance_other_schema.unrelated_sequence TO %s`,
		},
		{
			name:  "column grant",
			setup: []string{},
			grant: `GRANT SELECT (name) ON atlas_records TO %s`,
		},
		{
			name:  "usage on another schema",
			setup: []string{`CREATE SCHEMA maintenance_other_schema`},
			grant: `GRANT USAGE ON SCHEMA maintenance_other_schema TO %s`,
		},
		{
			name:  "public usage on another schema",
			setup: []string{`CREATE SCHEMA maintenance_other_schema`},
			grant: `GRANT USAGE ON SCHEMA maintenance_other_schema TO PUBLIC`,
		},
		{
			name:  "schema grant option on application schema",
			setup: []string{},
			grant: `GRANT USAGE ON SCHEMA public TO %s WITH GRANT OPTION`,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			db := newProvisionTestDatabase(t)
			db.provision(t, ProvisionFresh, db.migPass, db.runPass)
			db.migrate(t)

			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			databasePool, err := pgxpool.New(ctx, db.databaseURL)
			if err != nil {
				t.Fatalf("connect privilege test database: %v", err)
			}
			defer databasePool.Close()
			role := quoteIdentifier(db.maintenance)
			for _, statement := range tc.setup {
				if _, err := databasePool.Exec(ctx, strings.ReplaceAll(statement, "%s", role)); err != nil {
					t.Fatalf("apply test setup: %v", err)
				}
			}
			if _, err := databasePool.Exec(ctx, strings.ReplaceAll(tc.grant, "%s", role)); err != nil {
				t.Fatalf("grant test privilege: %v", err)
			}

			maintenancePool, err := pgxpool.New(ctx, db.maintenanceURL())
			if err != nil {
				t.Fatalf("connect maintenance database: %v", err)
			}
			defer maintenancePool.Close()
			err = VerifyMaintenancePrivileges(ctx, maintenancePool, MaintenancePrivilegeOptions{Role: db.maintenance, Database: db.databaseName})
			if !errors.Is(err, ErrMaintenancePrivilegesExcessive) {
				t.Fatalf("VerifyMaintenancePrivileges() error = %v, want ErrMaintenancePrivilegesExcessive", err)
			}
		})
	}
}
