package observability_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/otisjosh/Joseph-Otitigbe/internal/observability"
)

func TestDatabasePoolMetricsUnderActivity(t *testing.T) {
	databaseURL := os.Getenv("ATLAS_TEST_ADMIN_DATABASE_URL")
	if databaseURL == "" {
		databaseURL = os.Getenv("DATABASE_URL")
	}
	if databaseURL == "" {
		t.Skip("DATABASE_URL is not set; PostgreSQL metrics integration test skipped")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	config, err := pgxpool.ParseConfig(databaseURL)
	if err != nil {
		t.Fatalf("parse metrics-test database URL: %v", err)
	}
	config.MaxConns = 5
	pool, err := pgxpool.NewWithConfig(ctx, config)
	if err != nil {
		t.Fatalf("connect metrics-test database: %v", err)
	}
	defer pool.Close()

	metrics := observability.NewMetrics()
	metrics.RegisterDatabasePool(pool)
	output := scrape(t, metrics)
	if !strings.Contains(output, `atlas_db_pool_connections{state="max"} 5`) {
		t.Fatalf("idle pool metrics did not expose the configured maximum\n%s", output)
	}

	conn, err := pool.Acquire(ctx)
	if err != nil {
		t.Fatalf("acquire pool connection: %v", err)
	}
	output = scrape(t, metrics)
	conn.Release()
	if !strings.Contains(output, `atlas_db_pool_connections{state="acquired"} 1`) {
		t.Fatalf("active pool metrics did not expose the acquired connection\n%s", output)
	}
	if !strings.Contains(output, "atlas_db_pool_acquires_total 1") {
		t.Fatalf("pool metrics did not expose the acquisition count\n%s", output)
	}
}

func scrape(t *testing.T, metrics *observability.Metrics) string {
	t.Helper()
	res := httptest.NewRecorder()
	metrics.Handler("").ServeHTTP(res, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	if res.Code != http.StatusOK {
		t.Fatalf("metrics response = %d", res.Code)
	}
	return res.Body.String()
}
