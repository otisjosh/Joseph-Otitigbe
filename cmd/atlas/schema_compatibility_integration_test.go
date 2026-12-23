package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/otisjosh/Joseph-Otitigbe/internal/postgres"
)

const compatibilityMigration18 = "migrations/000018_compatibility_test.up.sql"

// TestActualBinaryCompatibilityAcrossSchema18 proves the compatibility policy
// with real binaries: A' has embedded migrations through 17 but accepts a
// schema 18 database, while its migrator still refuses to run against 18.
func TestActualBinaryCompatibilityAcrossSchema18(t *testing.T) {
	if os.Getenv("DATABASE_URL") == "" {
		t.Skip("DATABASE_URL is not set; schema compatibility binary integration test skipped")
	}

	databaseURL := mainSchemaURL(t)
	baseEnv := atlasBinaryEnv(t, databaseURL)

	aPrime := buildAtlasBinary(t, "current")
	aExact := buildAtlasBinary(t, "exact17")
	binary18 := buildAtlasBinary(t, "migration18")

	runAtlasCommand(t, baseEnv, aPrime, "migrate")
	assertLedgerVersion(t, databaseURL, 17)
	assertServerServes(t, baseEnv, aPrime)

	runAtlasCommand(t, baseEnv, binary18, "migrate")
	assertLedgerVersion(t, databaseURL, 18)

	// A' must start and serve against the newer schema even though it has no
	// embedded migration 18 SQL.
	assertServerServes(t, baseEnv, aPrime)
	runAtlasCommand(t, baseEnv, aPrime, "db-check")
	runAtlasCommand(t, baseEnv, binary18, "db-check")

	before := ledgerVersions(t, databaseURL)
	if _, err := runAtlasCommandAllowFailure(baseEnv, aPrime, "migrate"); err == nil {
		t.Fatal("A' migrator accepted schema 18; want strict migrator rejection")
	}
	if after := ledgerVersions(t, databaseURL); !sameVersions(before, after) {
		t.Fatalf("A' migrator changed ledger on rejected schema 18: before %v after %v", before, after)
	}

	// B's migrator is a no-op on schema 18.
	runAtlasCommand(t, baseEnv, binary18, "migrate")
	if after := ledgerVersions(t, databaseURL); !sameVersions(before, after) {
		t.Fatalf("migrator 18 changed ledger on no-op run: before %v after %v", before, after)
	}

	// An exact 17..17 application must reject schema 18.
	if _, err := runAtlasCommandAllowFailure(baseEnv, aExact, "db-check"); err == nil {
		t.Fatal("exact 17..17 application accepted schema 18")
	}

	// Schema 19 exceeds the compile-time maximum and must fail closed at
	// startup and db-check.
	insertLedgerVersion(t, databaseURL, 19)
	if _, err := runAtlasCommandAllowFailure(baseEnv, aPrime, "db-check"); err == nil {
		t.Fatal("application accepted schema 19")
	}
	assertServerFails(t, baseEnv, aPrime)
}

func buildAtlasBinary(t *testing.T, mode string) string {
	t.Helper()
	root := repoRoot(t)
	out := filepath.Join(t.TempDir(), "atlas")
	args := []string{"build", "-o", out}

	if mode != "current" {
		sourcePath := filepath.Join(root, "internal", "postgres", "migrate.go")
		source, err := os.ReadFile(sourcePath)
		if err != nil {
			t.Fatalf("read migrate.go: %v", err)
		}
		modified := string(source)
		overlay := map[string]string{}

		switch mode {
		case "exact17":
			modified = strings.Replace(modified, "MaxCompatibleSchemaVersion int64 = 18", "MaxCompatibleSchemaVersion int64 = 17", 1)
		case "migration18":
			modified = strings.Replace(modified, "LatestSchemaVersion int64 = 17", "LatestSchemaVersion int64 = 18", 1)
			entry := "\t{version: 17, up: \"migrations/000017_add_webhook_delivery_retention_indexes.up.sql\"},\n"
			if !strings.Contains(modified, entry) {
				t.Fatalf("migration 17 entry not found")
			}
			modified = strings.Replace(modified, entry, entry+"\t{version: 18, up: \""+compatibilityMigration18+"\"},\n", 1)
			migrationPath := filepath.Join(t.TempDir(), "000018_compatibility_test.up.sql")
			if err := os.WriteFile(migrationPath, []byte("SELECT 1;\n"), 0o600); err != nil {
				t.Fatalf("write compatibility migration: %v", err)
			}
			overlay[filepath.Join(root, "internal", "postgres", compatibilityMigration18)] = migrationPath
		default:
			t.Fatalf("unknown binary mode %q", mode)
		}

		migratePath := filepath.Join(t.TempDir(), "migrate.go")
		if err := os.WriteFile(migratePath, []byte(modified), 0o600); err != nil {
			t.Fatalf("write overlay migrate.go: %v", err)
		}
		overlay[filepath.Join(root, "internal", "postgres", "migrate.go")] = migratePath
		overlayPath := filepath.Join(t.TempDir(), "overlay.json")
		overlayJSON, err := json.Marshal(map[string]any{"Replace": overlay})
		if err != nil {
			t.Fatalf("marshal build overlay: %v", err)
		}
		if err := os.WriteFile(overlayPath, overlayJSON, 0o600); err != nil {
			t.Fatalf("write build overlay: %v", err)
		}
		args = append(args, "-overlay="+overlayPath)
	}
	args = append(args, "./cmd/atlas")

	cmd := exec.Command("go", args...)
	cmd.Dir = root
	cmd.Env = os.Environ()
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("build atlas binary (%s): %v\n%s", mode, err, output)
	}
	return out
}

func repoRoot(t *testing.T) string {
	t.Helper()
	dir, err := os.Getwd()
	if err != nil {
		t.Fatalf("get working directory: %v", err)
	}
	for {
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
			return dir
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			t.Fatal("go.mod not found above test working directory")
		}
		dir = parent
	}
}

func atlasBinaryEnv(t *testing.T, databaseURL string) []string {
	t.Helper()
	values := map[string]string{
		"DATABASE_URL":                  mainRuntimeURL(t, databaseURL),
		"ATLAS_MIGRATION_DATABASE_URL":  mainMigrationURL(t, databaseURL),
		"ATLAS_DATABASE_SSL_MODE":       postgres.DatabaseSSLModeDisable,
		"ATLAS_DATABASE_NAME":           mainDatabaseName(t, databaseURL),
		"ATLAS_BOOTSTRAP_ROLE":          testRoleSetting("ATLAS_BOOTSTRAP_ROLE", "postgres"),
		"ATLAS_MIGRATION_ROLE":          testRoleSetting("ATLAS_MIGRATION_ROLE", "atlas_migrator"),
		"ATLAS_RUNTIME_ROLE":            testRoleSetting("ATLAS_RUNTIME_ROLE", "atlas_runtime"),
		"ATLAS_MAINTENANCE_ROLE":        testRoleSetting("ATLAS_MAINTENANCE_ROLE", "atlas_maintenance"),
		"ATLAS_DB_POOL_MAX_CONNS":       "2",
		"ATLAS_MIGRATION_TIMEOUT":       "30s",
		"ATLAS_WEBHOOK_POLL_INTERVAL":   "100ms",
		"ATLAS_METRICS_ADDR":            "",
		"ATLAS_RATE_LIMIT_PER_IP":       "10000",
		"ATLAS_RATE_LIMIT_PER_KEY":      "10000",
		"ATLAS_MAX_CONCURRENT_REQUESTS": "256",
	}
	return replaceEnvironment(os.Environ(), values)
}

func replaceEnvironment(base []string, values map[string]string) []string {
	result := make([]string, 0, len(base)+len(values))
	for _, entry := range base {
		key := entry
		if index := strings.IndexByte(entry, '='); index >= 0 {
			key = entry[:index]
		}
		if _, replaced := values[key]; replaced {
			continue
		}
		result = append(result, entry)
	}
	for key, value := range values {
		result = append(result, key+"="+value)
	}
	return result
}

func runAtlasCommand(t *testing.T, env []string, binary string, args ...string) string {
	t.Helper()
	output, err := runAtlasCommandAllowFailure(env, binary, args...)
	if err != nil {
		t.Fatalf("atlas %s failed: %v\n%s", strings.Join(args, " "), err, output)
	}
	return output
}

func runAtlasCommandAllowFailure(env []string, binary string, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, binary, args...)
	cmd.Env = env
	output, err := cmd.CombinedOutput()
	return string(output), err
}

func assertServerServes(t *testing.T, env []string, binary string) {
	t.Helper()
	port := freePort(t)
	cmd := exec.Command(binary)
	cmd.Dir = repoRoot(t)
	cmd.Env = replaceEnvironment(env, map[string]string{"ATLAS_ADDR": "127.0.0.1:" + port})
	var output bytes.Buffer
	cmd.Stdout = &output
	cmd.Stderr = &output
	if err := cmd.Start(); err != nil {
		t.Fatalf("start atlas server: %v", err)
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	defer func() {
		_ = cmd.Process.Kill()
		select {
		case <-done:
		case <-time.After(time.Second):
		}
	}()

	client := http.Client{Timeout: 500 * time.Millisecond}
	baseURL := "http://127.0.0.1:" + port
	for attempt := 0; attempt < 100; attempt++ {
		select {
		case err := <-done:
			t.Fatalf("atlas server exited before serving: %v\n%s", err, output.String())
		default:
		}
		resp, err := client.Get(baseURL + "/healthz")
		if err == nil {
			_ = resp.Body.Close()
			if resp.StatusCode == http.StatusOK {
				break
			}
		}
		if attempt == 99 {
			t.Fatalf("atlas server did not become healthy\n%s", output.String())
		}
		time.Sleep(50 * time.Millisecond)
	}

	ready, err := client.Get(baseURL + "/readyz")
	if err != nil {
		t.Fatalf("GET /readyz: %v", err)
	}
	_ = ready.Body.Close()
	if ready.StatusCode != http.StatusOK {
		t.Fatalf("GET /readyz = %d, want 200\n%s", ready.StatusCode, output.String())
	}

	unauthorized, err := client.Get(baseURL + "/records")
	if err != nil {
		t.Fatalf("GET /records: %v", err)
	}
	_ = unauthorized.Body.Close()
	if unauthorized.StatusCode != http.StatusUnauthorized {
		t.Fatalf("GET /records = %d, want 401", unauthorized.StatusCode)
	}
}

func assertServerFails(t *testing.T, env []string, binary string) {
	t.Helper()
	port := freePort(t)
	cmd := exec.Command(binary)
	cmd.Dir = repoRoot(t)
	cmd.Env = replaceEnvironment(env, map[string]string{"ATLAS_ADDR": "127.0.0.1:" + port})
	var output bytes.Buffer
	cmd.Stdout = &output
	cmd.Stderr = &output
	if err := cmd.Start(); err != nil {
		t.Fatalf("start atlas server: %v", err)
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	select {
	case err := <-done:
		if err == nil {
			t.Fatalf("atlas server accepted incompatible schema\n%s", output.String())
		}
	case <-time.After(10 * time.Second):
		_ = cmd.Process.Kill()
		<-done
		t.Fatalf("atlas server did not fail closed on incompatible schema\n%s", output.String())
	}
}

func freePort(t *testing.T) string {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("allocate test port: %v", err)
	}
	defer listener.Close()
	return fmt.Sprintf("%d", listener.Addr().(*net.TCPAddr).Port)
}

func ledgerVersions(t *testing.T, databaseURL string) []int64 {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	pool, err := pgxpool.New(ctx, databaseURL)
	if err != nil {
		t.Fatalf("connect ledger inspection pool: %v", err)
	}
	defer pool.Close()
	state, err := postgres.InspectSchema(ctx, pool)
	if err != nil {
		t.Fatalf("inspect schema ledger: %v", err)
	}
	return state.AppliedVersions
}

func assertLedgerVersion(t *testing.T, databaseURL string, want int64) {
	t.Helper()
	versions := ledgerVersions(t, databaseURL)
	if len(versions) == 0 || versions[len(versions)-1] != want {
		t.Fatalf("schema ledger = %v, want last version %d", versions, want)
	}
}

func insertLedgerVersion(t *testing.T, databaseURL string, version int64) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	pool, err := pgxpool.New(ctx, databaseURL)
	if err != nil {
		t.Fatalf("connect ledger setup pool: %v", err)
	}
	defer pool.Close()
	if _, err := pool.Exec(ctx, `INSERT INTO atlas_schema_migrations (version) VALUES ($1)`, version); err != nil {
		t.Fatalf("insert schema ledger version %d: %v", version, err)
	}
}

func sameVersions(left, right []int64) bool {
	if len(left) != len(right) {
		return false
	}
	for index := range left {
		if left[index] != right[index] {
			return false
		}
	}
	return true
}
