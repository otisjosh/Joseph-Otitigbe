package postgres

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5/pgxpool"
)

const (
	DatabaseSSLModeDisable    = "disable"
	DatabaseSSLModeVerifyFull = "verify-full"
)

var ErrTLSConfig = errors.New("PostgreSQL TLS configuration is invalid")

func IsTLSConfigError(err error) bool {
	return errors.Is(err, ErrTLSConfig)
}

func tlsConfigError(message string) error {
	return fmt.Errorf("%w: %s", ErrTLSConfig, message)
}

// DatabaseTLSConfig is the validated TLS policy used for every Atlas database
// connection. The zero value is not valid; use LoadDatabaseTLSConfig.
type DatabaseTLSConfig struct {
	Mode  string
	roots *x509.CertPool
}

// LoadDatabaseTLSConfig reads the production TLS contract from the
// environment. verify-full is the secure default and requires a PEM CA bundle.
func LoadDatabaseTLSConfig(getenv func(string) string) (DatabaseTLSConfig, error) {
	mode := strings.TrimSpace(getenv("ATLAS_DATABASE_SSL_MODE"))
	if mode == "" {
		mode = DatabaseSSLModeVerifyFull
	}
	switch mode {
	case DatabaseSSLModeDisable:
		return DatabaseTLSConfig{Mode: mode}, nil
	case DatabaseSSLModeVerifyFull:
		caPEM := getenv("ATLAS_DATABASE_CA_CERT")
		if strings.TrimSpace(caPEM) == "" {
			return DatabaseTLSConfig{}, tlsConfigError("ATLAS_DATABASE_CA_CERT is required when ATLAS_DATABASE_SSL_MODE=verify-full")
		}
		roots, err := parseCACertPool(caPEM)
		if err != nil {
			return DatabaseTLSConfig{}, err
		}
		return DatabaseTLSConfig{Mode: mode, roots: roots}, nil
	default:
		return DatabaseTLSConfig{}, tlsConfigError("ATLAS_DATABASE_SSL_MODE must be disable or verify-full")
	}
}

func parseCACertPool(caPEM string) (*x509.CertPool, error) {
	pool := x509.NewCertPool()
	rest := []byte(caPEM)
	count := 0
	for {
		block, remaining := pem.Decode(rest)
		if block == nil {
			break
		}
		rest = remaining
		if block.Type != "CERTIFICATE" {
			return nil, tlsConfigError("ATLAS_DATABASE_CA_CERT must contain PEM certificate blocks")
		}
		cert, err := x509.ParseCertificate(block.Bytes)
		if err != nil {
			return nil, tlsConfigError("ATLAS_DATABASE_CA_CERT contains an invalid certificate")
		}
		if !cert.IsCA {
			return nil, tlsConfigError("ATLAS_DATABASE_CA_CERT must contain CA certificates")
		}
		pool.AddCert(cert)
		count++
	}
	if strings.TrimSpace(string(rest)) != "" {
		return nil, tlsConfigError("ATLAS_DATABASE_CA_CERT contains invalid trailing data")
	}
	if count == 0 {
		return nil, tlsConfigError("ATLAS_DATABASE_CA_CERT is not a valid PEM certificate")
	}
	return pool, nil
}

func (c DatabaseTLSConfig) tlsConfigForHost(host string) (*tls.Config, error) {
	if c.roots == nil {
		return nil, tlsConfigError("ATLAS_DATABASE_CA_CERT is not loaded")
	}
	host = strings.TrimSpace(host)
	if host == "" || strings.HasPrefix(host, "/") {
		return nil, tlsConfigError("ATLAS_DATABASE_SSL_MODE=verify-full requires a TCP database hostname")
	}
	return &tls.Config{
		RootCAs:    c.roots,
		ServerName: host,
		MinVersion: tls.VersionTLS12,
	}, nil
}

// Apply replaces any TLS settings and fallbacks parsed from the connection
// URL. Clearing fallbacks is required so a verification failure cannot retry
// with a weaker sslmode.
func (c DatabaseTLSConfig) Apply(config *pgxpool.Config) error {
	if config == nil || config.ConnConfig == nil {
		return tlsConfigError("PostgreSQL pool configuration is required")
	}
	config.ConnConfig.Fallbacks = nil
	switch c.Mode {
	case DatabaseSSLModeDisable:
		config.ConnConfig.TLSConfig = nil
		return nil
	case DatabaseSSLModeVerifyFull:
		tlsConfig, err := c.tlsConfigForHost(config.ConnConfig.Host)
		if err != nil {
			return err
		}
		config.ConnConfig.TLSConfig = tlsConfig
		return nil
	default:
		return tlsConfigError("ATLAS_DATABASE_SSL_MODE must be disable or verify-full")
	}
}

// OpenWithTLS parses the URL, applies the explicit TLS and pool policies, and
// verifies connectivity. It never retries with a weaker TLS mode.
func OpenWithTLS(ctx context.Context, databaseURL string, tlsConfig DatabaseTLSConfig, poolConfig DatabasePoolConfig) (*pgxpool.Pool, error) {
	if strings.TrimSpace(databaseURL) == "" {
		return nil, errors.New("DATABASE_URL is required")
	}
	config, err := pgxpool.ParseConfig(databaseURL)
	if err != nil {
		return nil, fmt.Errorf("parse DATABASE_URL: %w", err)
	}
	if err := tlsConfig.Apply(config); err != nil {
		return nil, fmt.Errorf("configure PostgreSQL TLS: %w", err)
	}
	if err := poolConfig.Apply(config); err != nil {
		return nil, fmt.Errorf("configure PostgreSQL pool: %w", err)
	}
	pool, err := pgxpool.NewWithConfig(ctx, config)
	if err != nil {
		return nil, fmt.Errorf("create PostgreSQL pool: %w", err)
	}
	if err := pool.Ping(ctx); err != nil {
		pool.Close()
		return nil, fmt.Errorf("connect to PostgreSQL: %w", err)
	}
	return pool, nil
}
