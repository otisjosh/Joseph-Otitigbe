package postgres

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

func TestDefaultDatabasePoolConfig(t *testing.T) {
	want := DatabasePoolConfig{
		MaxConns:          DefaultDatabasePoolMaxConns,
		MinConns:          DefaultDatabasePoolMinConns,
		MaxConnLifetime:   DefaultDatabasePoolMaxConnLifetime,
		MaxConnIdleTime:   DefaultDatabasePoolMaxConnIdleTime,
		HealthCheckPeriod: DefaultDatabasePoolHealthCheckPeriod,
		ConnectTimeout:    DefaultDatabaseConnectTimeout,
	}
	if got := DefaultDatabasePoolConfig(); got != want {
		t.Fatalf("DefaultDatabasePoolConfig() = %+v, want %+v", got, want)
	}

	poolConfig, err := pgxpool.ParseConfig("postgres://user@db.example.test:5432/atlas?sslmode=disable&pool_max_conns=99&pool_min_conns=9&pool_max_conn_lifetime=99h&pool_max_conn_idle_time=99h&pool_health_check_period=99h&pool_max_conn_lifetime_jitter=1h&pool_ping_timeout=1h&pool_min_idle_conns=7")
	if err != nil {
		t.Fatalf("parse pool URL: %v", err)
	}
	if err := DefaultDatabasePoolConfig().Apply(poolConfig); err != nil {
		t.Fatalf("Apply(default) error = %v", err)
	}
	if poolConfig.MaxConns != DefaultDatabasePoolMaxConns {
		t.Fatalf("MaxConns = %d, want %d", poolConfig.MaxConns, DefaultDatabasePoolMaxConns)
	}
	if poolConfig.MinConns != DefaultDatabasePoolMinConns {
		t.Fatalf("MinConns = %d, want %d", poolConfig.MinConns, DefaultDatabasePoolMinConns)
	}
	if poolConfig.MinIdleConns != 0 {
		t.Fatalf("MinIdleConns = %d, want 0", poolConfig.MinIdleConns)
	}
	if poolConfig.MaxConnLifetime != DefaultDatabasePoolMaxConnLifetime {
		t.Fatalf("MaxConnLifetime = %v, want %v", poolConfig.MaxConnLifetime, DefaultDatabasePoolMaxConnLifetime)
	}
	if poolConfig.MaxConnLifetimeJitter != 0 {
		t.Fatalf("MaxConnLifetimeJitter = %v, want 0", poolConfig.MaxConnLifetimeJitter)
	}
	if poolConfig.MaxConnIdleTime != DefaultDatabasePoolMaxConnIdleTime {
		t.Fatalf("MaxConnIdleTime = %v, want %v", poolConfig.MaxConnIdleTime, DefaultDatabasePoolMaxConnIdleTime)
	}
	if poolConfig.HealthCheckPeriod != DefaultDatabasePoolHealthCheckPeriod {
		t.Fatalf("HealthCheckPeriod = %v, want %v", poolConfig.HealthCheckPeriod, DefaultDatabasePoolHealthCheckPeriod)
	}
	if poolConfig.PingTimeout != DefaultDatabaseConnectTimeout {
		t.Fatalf("PingTimeout = %v, want %v", poolConfig.PingTimeout, DefaultDatabaseConnectTimeout)
	}
	if poolConfig.ConnConfig.ConnectTimeout != DefaultDatabaseConnectTimeout {
		t.Fatalf("ConnectTimeout = %v, want %v", poolConfig.ConnConfig.ConnectTimeout, DefaultDatabaseConnectTimeout)
	}
}

func TestLoadDatabasePoolConfigDefaults(t *testing.T) {
	config, err := LoadDatabasePoolConfig(func(string) string { return "" })
	if err != nil {
		t.Fatalf("LoadDatabasePoolConfig() error = %v", err)
	}
	if config != DefaultDatabasePoolConfig() {
		t.Fatalf("default loaded config = %+v, want %+v", config, DefaultDatabasePoolConfig())
	}
}

func TestLoadDatabasePoolConfigCustom(t *testing.T) {
	values := map[string]string{
		"ATLAS_DB_POOL_MAX_CONNS":           "8",
		"ATLAS_DB_POOL_MIN_CONNS":           "2",
		"ATLAS_DB_POOL_MAX_CONN_LIFETIME":   "2h",
		"ATLAS_DB_POOL_MAX_CONN_IDLE_TIME":  "15m",
		"ATLAS_DB_POOL_HEALTH_CHECK_PERIOD": "45s",
		"ATLAS_DB_CONNECT_TIMEOUT":          "7s",
	}
	config, err := LoadDatabasePoolConfig(func(key string) string { return values[key] })
	if err != nil {
		t.Fatalf("LoadDatabasePoolConfig() error = %v", err)
	}
	want := DatabasePoolConfig{
		MaxConns:          8,
		MinConns:          2,
		MaxConnLifetime:   2 * time.Hour,
		MaxConnIdleTime:   15 * time.Minute,
		HealthCheckPeriod: 45 * time.Second,
		ConnectTimeout:    7 * time.Second,
	}
	if config != want {
		t.Fatalf("custom pool config = %+v, want %+v", config, want)
	}
}

func TestLoadDatabasePoolConfigRejectsInvalidValues(t *testing.T) {
	tests := []struct {
		name string
		env  map[string]string
		want string
	}{
		{name: "max zero", env: map[string]string{"ATLAS_DB_POOL_MAX_CONNS": "0"}, want: "ATLAS_DB_POOL_MAX_CONNS"},
		{name: "max negative", env: map[string]string{"ATLAS_DB_POOL_MAX_CONNS": "-1"}, want: "ATLAS_DB_POOL_MAX_CONNS"},
		{name: "max not numeric", env: map[string]string{"ATLAS_DB_POOL_MAX_CONNS": "many"}, want: "ATLAS_DB_POOL_MAX_CONNS"},
		{name: "max unreasonable", env: map[string]string{"ATLAS_DB_POOL_MAX_CONNS": "51"}, want: "ATLAS_DB_POOL_MAX_CONNS"},
		{name: "min negative", env: map[string]string{"ATLAS_DB_POOL_MIN_CONNS": "-1"}, want: "ATLAS_DB_POOL_MIN_CONNS"},
		{name: "min not numeric", env: map[string]string{"ATLAS_DB_POOL_MIN_CONNS": "some"}, want: "ATLAS_DB_POOL_MIN_CONNS"},
		{name: "min exceeds max", env: map[string]string{"ATLAS_DB_POOL_MAX_CONNS": "5", "ATLAS_DB_POOL_MIN_CONNS": "6"}, want: "ATLAS_DB_POOL_MIN_CONNS"},
		{name: "lifetime too short", env: map[string]string{"ATLAS_DB_POOL_MAX_CONN_LIFETIME": "30s"}, want: "ATLAS_DB_POOL_MAX_CONN_LIFETIME"},
		{name: "lifetime too long", env: map[string]string{"ATLAS_DB_POOL_MAX_CONN_LIFETIME": "48h"}, want: "ATLAS_DB_POOL_MAX_CONN_LIFETIME"},
		{name: "lifetime invalid", env: map[string]string{"ATLAS_DB_POOL_MAX_CONN_LIFETIME": "eventually"}, want: "ATLAS_DB_POOL_MAX_CONN_LIFETIME"},
		{name: "idle too short", env: map[string]string{"ATLAS_DB_POOL_MAX_CONN_IDLE_TIME": "30s"}, want: "ATLAS_DB_POOL_MAX_CONN_IDLE_TIME"},
		{name: "idle too long", env: map[string]string{"ATLAS_DB_POOL_MAX_CONN_IDLE_TIME": "24h"}, want: "ATLAS_DB_POOL_MAX_CONN_IDLE_TIME"},
		{name: "idle exceeds lifetime", env: map[string]string{"ATLAS_DB_POOL_MAX_CONN_LIFETIME": "30m", "ATLAS_DB_POOL_MAX_CONN_IDLE_TIME": "45m"}, want: "ATLAS_DB_POOL_MAX_CONN_IDLE_TIME"},
		{name: "health too short", env: map[string]string{"ATLAS_DB_POOL_HEALTH_CHECK_PERIOD": "500ms"}, want: "ATLAS_DB_POOL_HEALTH_CHECK_PERIOD"},
		{name: "health too long", env: map[string]string{"ATLAS_DB_POOL_HEALTH_CHECK_PERIOD": "10m"}, want: "ATLAS_DB_POOL_HEALTH_CHECK_PERIOD"},
		{name: "health exceeds idle", env: map[string]string{"ATLAS_DB_POOL_MAX_CONN_IDLE_TIME": "1m", "ATLAS_DB_POOL_HEALTH_CHECK_PERIOD": "5m"}, want: "ATLAS_DB_POOL_HEALTH_CHECK_PERIOD"},
		{name: "connect too short", env: map[string]string{"ATLAS_DB_CONNECT_TIMEOUT": "500ms"}, want: "ATLAS_DB_CONNECT_TIMEOUT"},
		{name: "connect too long", env: map[string]string{"ATLAS_DB_CONNECT_TIMEOUT": "1m"}, want: "ATLAS_DB_CONNECT_TIMEOUT"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := LoadDatabasePoolConfig(func(key string) string { return tt.env[key] })
			if err == nil {
				t.Fatal("LoadDatabasePoolConfig() accepted an invalid configuration")
			}
			if !IsPoolConfigError(err) {
				t.Fatalf("error = %v, want pool configuration error", err)
			}
			if !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("error = %q, want it to mention %s", err, tt.want)
			}
		})
	}
}

func TestDatabasePoolConfigApplyRejectsZeroValue(t *testing.T) {
	config, err := pgxpool.ParseConfig("postgres://user@localhost:5432/atlas?sslmode=disable")
	if err != nil {
		t.Fatalf("parse test URL: %v", err)
	}
	if err := (DatabasePoolConfig{}).Apply(config); err == nil || !IsPoolConfigError(err) {
		t.Fatalf("Apply(zero value) error = %v, want pool configuration error", err)
	}
}

func TestDatabasePoolConfigApplyPreservesTLSVerification(t *testing.T) {
	material := newTestTLSMaterial(t, "db.example.test")
	tlsConfig := testDatabaseTLSConfig(t, DatabaseSSLModeVerifyFull, material.caPEM)
	poolConfig, err := pgxpool.ParseConfig("postgres://user@db.example.test:5432/atlas?sslmode=prefer")
	if err != nil {
		t.Fatalf("parse test URL: %v", err)
	}
	if err := tlsConfig.Apply(poolConfig); err != nil {
		t.Fatalf("Apply(TLS) error = %v", err)
	}
	if err := DefaultDatabasePoolConfig().Apply(poolConfig); err != nil {
		t.Fatalf("Apply(pool) error = %v", err)
	}
	if poolConfig.ConnConfig.TLSConfig == nil {
		t.Fatal("pool configuration removed TLS")
	}
	if poolConfig.ConnConfig.TLSConfig.InsecureSkipVerify {
		t.Fatal("pool configuration disabled TLS certificate verification")
	}
	if poolConfig.ConnConfig.TLSConfig.ServerName != "db.example.test" {
		t.Fatalf("TLS ServerName = %q, want db.example.test", poolConfig.ConnConfig.TLSConfig.ServerName)
	}
	if len(poolConfig.ConnConfig.Fallbacks) != 0 {
		t.Fatal("pool configuration retained TLS fallbacks")
	}
}

func TestOpenWithTLSConnectionTimeoutIsBounded(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen for timeout test: %v", err)
	}
	defer listener.Close()
	go func() {
		conn, err := listener.Accept()
		if err != nil {
			return
		}
		defer conn.Close()
		_, _ = io.Copy(io.Discard, conn)
	}()

	poolConfig := DefaultDatabasePoolConfig()
	poolConfig.ConnectTimeout = time.Second
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	start := time.Now()
	_, err = OpenWithTLS(ctx, fmt.Sprintf("postgres://user@%s/atlas?sslmode=disable", listener.Addr()), DatabaseTLSConfig{Mode: DatabaseSSLModeDisable}, poolConfig)
	elapsed := time.Since(start)
	if err == nil {
		t.Fatal("OpenWithTLS() succeeded against a non-responsive server")
	}
	if elapsed > 3*time.Second {
		t.Fatalf("connection attempt took %v, want a bounded timeout below 3s", elapsed)
	}
}

func TestOpenWithTLSHonorsCanceledContext(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err := OpenWithTLS(ctx, "postgres://user@127.0.0.1:1/atlas?sslmode=disable", DatabaseTLSConfig{Mode: DatabaseSSLModeDisable}, DefaultDatabasePoolConfig())
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("OpenWithTLS() error = %v, want context.Canceled", err)
	}
}

func TestOpenWithTLSClosesPoolAfterFailedInitialization(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen for failed-initialization test: %v", err)
	}
	defer listener.Close()
	serverClosed := make(chan struct{})
	go func() {
		conn, err := listener.Accept()
		if err != nil {
			return
		}
		defer conn.Close()
		_, _ = io.Copy(io.Discard, conn)
		close(serverClosed)
	}()

	poolConfig := DefaultDatabasePoolConfig()
	poolConfig.ConnectTimeout = time.Second
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	pool, err := OpenWithTLS(ctx, fmt.Sprintf("postgres://user@%s/atlas?sslmode=disable", listener.Addr()), DatabaseTLSConfig{Mode: DatabaseSSLModeDisable}, poolConfig)
	if err == nil {
		pool.Close()
		t.Fatal("OpenWithTLS() succeeded against a non-responsive server")
	}
	select {
	case <-serverClosed:
	case <-time.After(3 * time.Second):
		t.Fatal("failed pool initialization did not close its database connection")
	}
}

func TestOpenAppliesDefaultPoolConfig(t *testing.T) {
	databaseURL := os.Getenv("DATABASE_URL")
	if databaseURL == "" {
		t.Skip("DATABASE_URL is not set; PostgreSQL pool integration test skipped")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	pool, err := Open(ctx, databaseURL)
	if err != nil {
		t.Fatalf("Open() error = %v", err)
	}
	defer pool.Close()
	got := pool.Config()
	want := DefaultDatabasePoolConfig()
	if got.MaxConns != want.MaxConns || got.MinConns != want.MinConns || got.MaxConnLifetime != want.MaxConnLifetime || got.MaxConnIdleTime != want.MaxConnIdleTime || got.HealthCheckPeriod != want.HealthCheckPeriod || got.ConnConfig.ConnectTimeout != want.ConnectTimeout {
		t.Fatalf("test/tooling pool config = %+v, want %+v", got, want)
	}
}

func TestOpenWithTLSAppliesPoolConfig(t *testing.T) {
	databaseURL := os.Getenv("DATABASE_URL")
	if databaseURL == "" {
		t.Skip("DATABASE_URL is not set; PostgreSQL pool integration test skipped")
	}
	poolConfig := DefaultDatabasePoolConfig()
	poolConfig.MaxConns = 2
	poolConfig.MinConns = 0
	poolConfig.MaxConnLifetime = 10 * time.Minute
	poolConfig.MaxConnIdleTime = 2 * time.Minute
	poolConfig.HealthCheckPeriod = 10 * time.Second
	poolConfig.ConnectTimeout = 3 * time.Second
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	pool, err := OpenWithTLS(ctx, databaseURL, DatabaseTLSConfig{Mode: DatabaseSSLModeDisable}, poolConfig)
	if err != nil {
		t.Fatalf("OpenWithTLS() error = %v", err)
	}
	defer pool.Close()
	got := pool.Config()
	if got.MaxConns != poolConfig.MaxConns || got.MinConns != poolConfig.MinConns || got.MaxConnLifetime != poolConfig.MaxConnLifetime || got.MaxConnIdleTime != poolConfig.MaxConnIdleTime || got.HealthCheckPeriod != poolConfig.HealthCheckPeriod || got.ConnConfig.ConnectTimeout != poolConfig.ConnectTimeout {
		t.Fatalf("applied pool config = %+v, want %+v", got, poolConfig)
	}
	var one int
	if err := pool.QueryRow(ctx, "SELECT 1").Scan(&one); err != nil {
		t.Fatalf("query through configured pool error = %v", err)
	}
	if one != 1 {
		t.Fatalf("SELECT 1 = %d, want 1", one)
	}
}

func TestOpenWithTLSPoolExhaustionHonorsContext(t *testing.T) {
	databaseURL := os.Getenv("DATABASE_URL")
	if databaseURL == "" {
		t.Skip("DATABASE_URL is not set; PostgreSQL pool integration test skipped")
	}
	poolConfig := DefaultDatabasePoolConfig()
	poolConfig.MaxConns = 1
	poolConfig.MinConns = 0
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	pool, err := OpenWithTLS(ctx, databaseURL, DatabaseTLSConfig{Mode: DatabaseSSLModeDisable}, poolConfig)
	if err != nil {
		t.Fatalf("OpenWithTLS() error = %v", err)
	}
	defer pool.Close()
	held, err := pool.Acquire(ctx)
	if err != nil {
		t.Fatalf("Acquire() error = %v", err)
	}
	defer held.Release()
	waitCtx, waitCancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer waitCancel()
	if _, err := pool.Acquire(waitCtx); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("exhausted pool Acquire() error = %v, want context deadline exceeded", err)
	}
}
