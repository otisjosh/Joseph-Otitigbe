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
	migPass      string
	runPass      string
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
	migPass := randomPassword(t)
	runPass := randomPassword(t)
	if _, err := adminPool.Exec(ctx, `CREATE DATABASE `+pgx.Identifier{databaseName}.Sanitize()); err != nil {
		adminPool.Close()
		t.Skipf("privilege-test database creation unavailable: %v", err)
	}
	databaseURL := replaceDatabaseURL(t, adminURL, databaseName)
	testDB := &provisionTestDatabase{
		adminURL: adminURL, databaseURL: databaseURL, databaseName: databaseName,
		adminPool: adminPool, adminRole: adminRole, migration: migrationRole,
		runtime: runtimeRole, bootstrap: bootstrapRole, migPass: migPass, runPass: runPass,
	}
	t.Cleanup(func() {
		cleanupCtx, cleanupCancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cleanupCancel()
		_, _ = adminPool.Exec(cleanupCtx, `DROP DATABASE IF EXISTS `+pgx.Identifier{databaseName}.Sanitize()+` WITH (FORCE)`)
		for _, role := range []string{migrationRole, runtimeRole, bootstrapRole} {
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
		Mode:              mode,
		BootstrapRole:     db.adminRole,
		MigrationRole:     db.migration,
		RuntimeRole:       db.runtime,
		MigrationPassword: migrationPassword,
		RuntimePassword:   runtimePassword,
		DatabaseName:      db.databaseName,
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
	if count != 15 {
		t.Fatalf("ledger count = %d, want 15", count)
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
