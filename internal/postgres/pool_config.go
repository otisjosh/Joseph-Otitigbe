package postgres

import (
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

const (
	DefaultDatabasePoolMaxConns          int32 = 5
	DefaultDatabasePoolMinConns          int32 = 0
	DefaultDatabasePoolMaxConnLifetime         = 30 * time.Minute
	DefaultDatabasePoolMaxConnIdleTime         = 5 * time.Minute
	DefaultDatabasePoolHealthCheckPeriod       = 30 * time.Second
	DefaultDatabaseConnectTimeout              = 5 * time.Second

	maxDatabasePoolConns = 50

	minDatabasePoolMaxConnLifetime = time.Minute
	maxDatabasePoolMaxConnLifetime = 24 * time.Hour
	minDatabasePoolMaxConnIdleTime = time.Minute
	maxDatabasePoolMaxConnIdleTime = 12 * time.Hour
	minDatabasePoolHealthCheck     = time.Second
	maxDatabasePoolHealthCheck     = 5 * time.Minute
	minDatabaseConnectTimeout      = time.Second
	maxDatabaseConnectTimeout      = 30 * time.Second
)

var ErrPoolConfig = errors.New("PostgreSQL pool configuration is invalid")

func IsPoolConfigError(err error) bool {
	return errors.Is(err, ErrPoolConfig)
}

func poolConfigError(message string) error {
	return fmt.Errorf("%w: %s", ErrPoolConfig, message)
}

// DatabasePoolConfig is the validated connection-pool policy shared by every
// Atlas database command. The zero value is not valid; use
// LoadDatabasePoolConfig or DefaultDatabasePoolConfig.
type DatabasePoolConfig struct {
	MaxConns          int32
	MinConns          int32
	MaxConnLifetime   time.Duration
	MaxConnIdleTime   time.Duration
	HealthCheckPeriod time.Duration
	ConnectTimeout    time.Duration
}

func DefaultDatabasePoolConfig() DatabasePoolConfig {
	return DatabasePoolConfig{
		MaxConns:          DefaultDatabasePoolMaxConns,
		MinConns:          DefaultDatabasePoolMinConns,
		MaxConnLifetime:   DefaultDatabasePoolMaxConnLifetime,
		MaxConnIdleTime:   DefaultDatabasePoolMaxConnIdleTime,
		HealthCheckPeriod: DefaultDatabasePoolHealthCheckPeriod,
		ConnectTimeout:    DefaultDatabaseConnectTimeout,
	}
}

// LoadDatabasePoolConfig reads and validates the explicit pool policy. The
// defaults are deliberately conservative for one Atlas application instance
// sharing a managed PostgreSQL connection budget with migration, provisioning,
// administrative, and monitoring clients.
func LoadDatabasePoolConfig(getenv func(string) string) (DatabasePoolConfig, error) {
	config := DefaultDatabasePoolConfig()

	maxConns, err := loadPoolInteger(getenv, "ATLAS_DB_POOL_MAX_CONNS", config.MaxConns, 1)
	if err != nil {
		return DatabasePoolConfig{}, err
	}
	config.MaxConns = maxConns

	minConns, err := loadPoolInteger(getenv, "ATLAS_DB_POOL_MIN_CONNS", config.MinConns, 0)
	if err != nil {
		return DatabasePoolConfig{}, err
	}
	config.MinConns = minConns

	if config.MaxConnLifetime, err = loadPoolDuration(getenv, "ATLAS_DB_POOL_MAX_CONN_LIFETIME", config.MaxConnLifetime, minDatabasePoolMaxConnLifetime, maxDatabasePoolMaxConnLifetime); err != nil {
		return DatabasePoolConfig{}, err
	}
	if config.MaxConnIdleTime, err = loadPoolDuration(getenv, "ATLAS_DB_POOL_MAX_CONN_IDLE_TIME", config.MaxConnIdleTime, minDatabasePoolMaxConnIdleTime, maxDatabasePoolMaxConnIdleTime); err != nil {
		return DatabasePoolConfig{}, err
	}
	if config.HealthCheckPeriod, err = loadPoolDuration(getenv, "ATLAS_DB_POOL_HEALTH_CHECK_PERIOD", config.HealthCheckPeriod, minDatabasePoolHealthCheck, maxDatabasePoolHealthCheck); err != nil {
		return DatabasePoolConfig{}, err
	}
	if config.ConnectTimeout, err = loadPoolDuration(getenv, "ATLAS_DB_CONNECT_TIMEOUT", config.ConnectTimeout, minDatabaseConnectTimeout, maxDatabaseConnectTimeout); err != nil {
		return DatabasePoolConfig{}, err
	}

	if err := config.validate(); err != nil {
		return DatabasePoolConfig{}, err
	}
	return config, nil
}

func loadPoolInteger(getenv func(string) string, key string, fallback, min int32) (int32, error) {
	raw := strings.TrimSpace(getenv(key))
	if raw == "" {
		return fallback, nil
	}
	value, err := strconv.ParseInt(raw, 10, 32)
	if err != nil || value < int64(min) || value > maxDatabasePoolConns {
		return 0, poolConfigError(fmt.Sprintf("%s must be an integer between %d and %d", key, min, maxDatabasePoolConns))
	}
	return int32(value), nil
}

func loadPoolDuration(getenv func(string) string, key string, fallback, min, max time.Duration) (time.Duration, error) {
	raw := strings.TrimSpace(getenv(key))
	if raw == "" {
		return fallback, nil
	}
	value, err := time.ParseDuration(raw)
	if err != nil || value < min || value > max {
		return 0, poolConfigError(fmt.Sprintf("%s must be a duration between %s and %s", key, min, max))
	}
	return value, nil
}

func (c DatabasePoolConfig) validate() error {
	if c.MaxConns < 1 || c.MaxConns > maxDatabasePoolConns {
		return poolConfigError(fmt.Sprintf("ATLAS_DB_POOL_MAX_CONNS must be between 1 and %d", maxDatabasePoolConns))
	}
	if c.MinConns < 0 || c.MinConns > c.MaxConns {
		return poolConfigError("ATLAS_DB_POOL_MIN_CONNS must be between 0 and ATLAS_DB_POOL_MAX_CONNS")
	}
	if c.MaxConnLifetime < minDatabasePoolMaxConnLifetime || c.MaxConnLifetime > maxDatabasePoolMaxConnLifetime {
		return poolConfigError(fmt.Sprintf("ATLAS_DB_POOL_MAX_CONN_LIFETIME must be a duration between %s and %s", minDatabasePoolMaxConnLifetime, maxDatabasePoolMaxConnLifetime))
	}
	if c.MaxConnIdleTime < minDatabasePoolMaxConnIdleTime || c.MaxConnIdleTime > maxDatabasePoolMaxConnIdleTime {
		return poolConfigError(fmt.Sprintf("ATLAS_DB_POOL_MAX_CONN_IDLE_TIME must be a duration between %s and %s", minDatabasePoolMaxConnIdleTime, maxDatabasePoolMaxConnIdleTime))
	}
	if c.MaxConnIdleTime > c.MaxConnLifetime {
		return poolConfigError("ATLAS_DB_POOL_MAX_CONN_IDLE_TIME must not exceed ATLAS_DB_POOL_MAX_CONN_LIFETIME")
	}
	if c.HealthCheckPeriod < minDatabasePoolHealthCheck || c.HealthCheckPeriod > maxDatabasePoolHealthCheck {
		return poolConfigError(fmt.Sprintf("ATLAS_DB_POOL_HEALTH_CHECK_PERIOD must be a duration between %s and %s", minDatabasePoolHealthCheck, maxDatabasePoolHealthCheck))
	}
	if c.HealthCheckPeriod > c.MaxConnIdleTime {
		return poolConfigError("ATLAS_DB_POOL_HEALTH_CHECK_PERIOD must not exceed ATLAS_DB_POOL_MAX_CONN_IDLE_TIME")
	}
	if c.ConnectTimeout < minDatabaseConnectTimeout || c.ConnectTimeout > maxDatabaseConnectTimeout {
		return poolConfigError(fmt.Sprintf("ATLAS_DB_CONNECT_TIMEOUT must be a duration between %s and %s", minDatabaseConnectTimeout, maxDatabaseConnectTimeout))
	}
	return nil
}

// Apply replaces URL-provided pool settings with the validated Atlas policy.
// It also clears URL-provided idle and lifetime-jitter settings so a connection
// URL cannot silently alter the configured pool bounds.
func (c DatabasePoolConfig) Apply(config *pgxpool.Config) error {
	if config == nil || config.ConnConfig == nil {
		return poolConfigError("PostgreSQL pool configuration is required")
	}
	if err := c.validate(); err != nil {
		return err
	}
	config.MaxConns = c.MaxConns
	config.MinConns = c.MinConns
	config.MinIdleConns = 0
	config.MaxConnLifetime = c.MaxConnLifetime
	config.MaxConnLifetimeJitter = 0
	config.MaxConnIdleTime = c.MaxConnIdleTime
	config.HealthCheckPeriod = c.HealthCheckPeriod
	config.PingTimeout = c.ConnectTimeout
	config.ConnConfig.ConnectTimeout = c.ConnectTimeout
	return nil
}
