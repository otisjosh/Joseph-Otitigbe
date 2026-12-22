package postgres

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/binary"
	"encoding/pem"
	"io"
	"math/big"
	"net"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

type testTLSMaterial struct {
	caPEM      string
	serverCert tls.Certificate
}

func newTestTLSMaterial(t *testing.T, dnsNames ...string) testTLSMaterial {
	t.Helper()
	caCert, caKey, caPEM := newTestCA(t)
	serverCert := newTestServerCert(t, caCert, caKey, dnsNames...)
	return testTLSMaterial{caPEM: caPEM, serverCert: serverCert}
}

func newTestCA(t *testing.T) (*x509.Certificate, *ecdsa.PrivateKey, string) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("generate test CA key: %v", err)
	}
	template := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: "Atlas test CA"},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(time.Hour),
		IsCA:                  true,
		BasicConstraintsValid: true,
		KeyUsage:              x509.KeyUsageCertSign | x509.KeyUsageCRLSign | x509.KeyUsageDigitalSignature,
	}
	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	if err != nil {
		t.Fatalf("create test CA certificate: %v", err)
	}
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatalf("parse test CA certificate: %v", err)
	}
	return cert, key, string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}))
}

func newTestServerCert(t *testing.T, ca *x509.Certificate, caKey *ecdsa.PrivateKey, dnsNames ...string) tls.Certificate {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("generate test server key: %v", err)
	}
	template := &x509.Certificate{
		SerialNumber: big.NewInt(2),
		Subject:      pkix.Name{CommonName: "localhost"},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(time.Hour),
		KeyUsage:     x509.KeyUsageDigitalSignature | x509.KeyUsageKeyEncipherment,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		DNSNames:     dnsNames,
	}
	der, err := x509.CreateCertificate(rand.Reader, template, ca, &key.PublicKey, caKey)
	if err != nil {
		t.Fatalf("create test server certificate: %v", err)
	}
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key}
}

func startTLSTestServer(t *testing.T, cert tls.Certificate) string {
	t.Helper()
	listener, err := tls.Listen("tcp", "127.0.0.1:0", &tls.Config{
		Certificates: []tls.Certificate{cert},
		MinVersion:   tls.VersionTLS12,
	})
	if err != nil {
		t.Fatalf("listen for TLS test server: %v", err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			go func(conn net.Conn) {
				defer conn.Close()
				if tlsConn, ok := conn.(*tls.Conn); ok {
					_ = tlsConn.Handshake()
				}
			}(conn)
		}
	}()
	return listener.Addr().String()
}

func testDatabaseTLSConfig(t *testing.T, mode, caPEM string) DatabaseTLSConfig {
	t.Helper()
	config, err := LoadDatabaseTLSConfig(func(key string) string {
		switch key {
		case "ATLAS_DATABASE_SSL_MODE":
			return mode
		case "ATLAS_DATABASE_CA_CERT":
			return caPEM
		default:
			return ""
		}
	})
	if err != nil {
		t.Fatalf("LoadDatabaseTLSConfig() error = %v", err)
	}
	return config
}

func dialTLS(t *testing.T, address string, config DatabaseTLSConfig, serverName string) error {
	t.Helper()
	tlsConfig, err := config.tlsConfigForHost(serverName)
	if err != nil {
		t.Fatalf("build TLS config: %v", err)
	}
	conn, err := tls.Dial("tcp", address, tlsConfig)
	if err != nil {
		return err
	}
	return conn.Close()
}

func TestLoadDatabaseTLSConfigSecureDefaultAndCAValidation(t *testing.T) {
	material := newTestTLSMaterial(t, "localhost")

	config, err := LoadDatabaseTLSConfig(func(key string) string {
		if key == "ATLAS_DATABASE_CA_CERT" {
			return material.caPEM
		}
		return ""
	})
	if err != nil {
		t.Fatalf("default TLS config error = %v", err)
	}
	if config.Mode != DatabaseSSLModeVerifyFull {
		t.Fatalf("default TLS mode = %q, want %q", config.Mode, DatabaseSSLModeVerifyFull)
	}

	for _, tc := range []struct {
		name string
		env  map[string]string
	}{
		{name: "missing CA", env: map[string]string{"ATLAS_DATABASE_SSL_MODE": DatabaseSSLModeVerifyFull}},
		{name: "invalid CA", env: map[string]string{"ATLAS_DATABASE_SSL_MODE": DatabaseSSLModeVerifyFull, "ATLAS_DATABASE_CA_CERT": "not a certificate"}},
		{name: "CA path instead of PEM", env: map[string]string{"ATLAS_DATABASE_SSL_MODE": DatabaseSSLModeVerifyFull, "ATLAS_DATABASE_CA_CERT": "/tmp/atlas-test-ca.pem"}},
		{name: "unsupported mode", env: map[string]string{"ATLAS_DATABASE_SSL_MODE": "require"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := LoadDatabaseTLSConfig(func(key string) string { return tc.env[key] }); err == nil {
				t.Fatal("LoadDatabaseTLSConfig() accepted invalid TLS configuration")
			}
		})
	}
}

func TestDatabaseTLSRejectsNonCACertificate(t *testing.T) {
	material := newTestTLSMaterial(t, "localhost")
	serverPEM := string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: material.serverCert.Certificate[0]}))
	if _, err := LoadDatabaseTLSConfig(func(key string) string {
		switch key {
		case "ATLAS_DATABASE_SSL_MODE":
			return DatabaseSSLModeVerifyFull
		case "ATLAS_DATABASE_CA_CERT":
			return serverPEM
		default:
			return ""
		}
	}); err == nil {
		t.Fatal("LoadDatabaseTLSConfig() accepted a non-CA certificate")
	}
}

func TestDatabaseTLSDisableIsExplicit(t *testing.T) {
	config := testDatabaseTLSConfig(t, DatabaseSSLModeDisable, "")
	poolConfig, err := pgxpool.ParseConfig("postgres://user@localhost:5432/atlas?sslmode=verify-full")
	if err != nil {
		t.Fatalf("parse test connection URL: %v", err)
	}
	if err := config.Apply(poolConfig); err != nil {
		t.Fatalf("Apply(disable) error = %v", err)
	}
	if poolConfig.ConnConfig.TLSConfig != nil {
		t.Fatal("disable mode retained a TLS configuration")
	}
	if len(poolConfig.ConnConfig.Fallbacks) != 0 {
		t.Fatal("disable mode retained TLS fallbacks")
	}
}

func TestDatabaseTLSVerifyFullKeepsHostnameVerificationAndClearsFallbacks(t *testing.T) {
	material := newTestTLSMaterial(t, "localhost")
	config := testDatabaseTLSConfig(t, DatabaseSSLModeVerifyFull, material.caPEM)
	poolConfig, err := pgxpool.ParseConfig("postgres://user@db.example.test:5432/atlas?sslmode=prefer")
	if err != nil {
		t.Fatalf("parse test connection URL: %v", err)
	}
	if err := config.Apply(poolConfig); err != nil {
		t.Fatalf("Apply(verify-full) error = %v", err)
	}
	if poolConfig.ConnConfig.TLSConfig == nil {
		t.Fatal("verify-full did not install a TLS configuration")
	}
	if poolConfig.ConnConfig.TLSConfig.InsecureSkipVerify {
		t.Fatal("verify-full disabled certificate verification")
	}
	if poolConfig.ConnConfig.TLSConfig.ServerName != "db.example.test" {
		t.Fatalf("TLS ServerName = %q, want db.example.test", poolConfig.ConnConfig.TLSConfig.ServerName)
	}
	if len(poolConfig.ConnConfig.Fallbacks) != 0 {
		t.Fatal("verify-full retained fallback connection modes")
	}
}

func TestDatabaseTLSHandshakeVerifiesCAAndHostname(t *testing.T) {
	material := newTestTLSMaterial(t, "localhost")
	address := startTLSTestServer(t, material.serverCert)
	config := testDatabaseTLSConfig(t, DatabaseSSLModeVerifyFull, material.caPEM)

	if err := dialTLS(t, address, config, "localhost"); err != nil {
		t.Fatalf("trusted TLS handshake error = %v", err)
	}
	if err := dialTLS(t, address, config, "127.0.0.1"); err == nil {
		t.Fatal("TLS handshake succeeded with a hostname mismatch")
	}
}

func TestDatabaseTLSHandshakeRejectsUntrustedCertificate(t *testing.T) {
	trusted := newTestTLSMaterial(t, "localhost")
	untrusted := newTestTLSMaterial(t, "localhost")
	address := startTLSTestServer(t, untrusted.serverCert)
	config := testDatabaseTLSConfig(t, DatabaseSSLModeVerifyFull, trusted.caPEM)
	if err := dialTLS(t, address, config, "localhost"); err == nil {
		t.Fatal("TLS handshake succeeded with an untrusted certificate")
	}
}

type testTLSProxy struct {
	listener  net.Listener
	target    string
	serverTLS *tls.Config
	t         *testing.T
}

func startTestTLSProxy(t *testing.T, target string, cert tls.Certificate) *testTLSProxy {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen for TLS proxy: %v", err)
	}
	proxy := &testTLSProxy{
		listener:  listener,
		target:    target,
		serverTLS: &tls.Config{Certificates: []tls.Certificate{cert}, MinVersion: tls.VersionTLS12},
		t:         t,
	}
	t.Cleanup(func() { _ = listener.Close() })
	go proxy.serve()
	return proxy
}

func (p *testTLSProxy) serve() {
	for {
		conn, err := p.listener.Accept()
		if err != nil {
			return
		}
		go p.handle(conn)
	}
}

func (p *testTLSProxy) handle(client net.Conn) {
	defer client.Close()
	var request [8]byte
	if _, err := io.ReadFull(client, request[:]); err != nil {
		return
	}
	if binary.BigEndian.Uint32(request[:4]) != 8 || binary.BigEndian.Uint32(request[4:]) != 80877103 {
		p.t.Log("proxy did not receive a PostgreSQL SSLRequest")
		return
	}
	if _, err := client.Write([]byte{'S'}); err != nil {
		return
	}
	tlsClient := tls.Server(client, p.serverTLS)
	if err := tlsClient.Handshake(); err != nil {
		p.t.Logf("proxy TLS handshake error: %v", err)
		return
	}
	backend, err := net.Dial("tcp", p.target)
	if err != nil {
		p.t.Logf("proxy backend dial %q error: %v", p.target, err)
		return
	}
	defer backend.Close()
	go func() { _, _ = io.Copy(backend, tlsClient) }()
	_, _ = io.Copy(tlsClient, backend)
}

func postgresProxyURL(t *testing.T, databaseURL string, proxy *testTLSProxy) string {
	t.Helper()
	parsed, err := url.Parse(databaseURL)
	if err != nil {
		t.Fatalf("parse DATABASE_URL: %v", err)
	}
	target := parsed.Host
	if target == "" || strings.HasPrefix(target, "/") {
		t.Skip("DATABASE_URL does not use a TCP host; PostgreSQL TLS integration test skipped")
	}
	if _, _, err := net.SplitHostPort(target); err != nil {
		target = net.JoinHostPort(target, "5432")
	}
	if proxy == nil {
		proxy = startTestTLSProxy(t, target, newTestTLSMaterial(t, "localhost").serverCert)
	}
	_, port, err := net.SplitHostPort(proxy.listener.Addr().String())
	if err != nil {
		t.Fatalf("inspect TLS proxy address: %v", err)
	}
	proxyURL := *parsed
	proxyURL.Host = net.JoinHostPort("localhost", port)
	query := proxyURL.Query()
	query.Set("sslmode", "disable")
	proxyURL.RawQuery = query.Encode()
	return proxyURL.String()
}

func testPostgresTarget(t *testing.T, databaseURL string) string {
	t.Helper()
	parsed, err := url.Parse(databaseURL)
	if err != nil {
		t.Fatalf("parse DATABASE_URL: %v", err)
	}
	target := parsed.Host
	if target == "" || strings.HasPrefix(target, "/") {
		t.Skip("DATABASE_URL does not use a TCP host; PostgreSQL TLS integration test skipped")
	}
	if _, _, err := net.SplitHostPort(target); err != nil {
		target = net.JoinHostPort(target, "5432")
	}
	return target
}

func TestOpenWithTLSVerifiesTrustedPostgreSQLServer(t *testing.T) {
	databaseURL := os.Getenv("DATABASE_URL")
	if databaseURL == "" {
		t.Skip("DATABASE_URL is not set; PostgreSQL TLS integration test skipped")
	}
	material := newTestTLSMaterial(t, "localhost")
	proxy := startTestTLSProxy(t, testPostgresTarget(t, databaseURL), material.serverCert)
	config := testDatabaseTLSConfig(t, DatabaseSSLModeVerifyFull, material.caPEM)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	pool, err := OpenWithTLS(ctx, postgresProxyURL(t, databaseURL, proxy), config, DefaultDatabasePoolConfig())
	if err != nil {
		t.Fatalf("OpenWithTLS() with trusted CA error = %v", err)
	}
	defer pool.Close()
	var one int
	if err := pool.QueryRow(ctx, "SELECT 1").Scan(&one); err != nil {
		t.Fatalf("query through verified TLS connection error = %v", err)
	}
	if one != 1 {
		t.Fatalf("SELECT 1 = %d, want 1", one)
	}
}

func TestOpenWithTLSRejectsUntrustedPostgreSQLServer(t *testing.T) {
	databaseURL := os.Getenv("DATABASE_URL")
	if databaseURL == "" {
		t.Skip("DATABASE_URL is not set; PostgreSQL TLS integration test skipped")
	}
	trusted := newTestTLSMaterial(t, "localhost")
	untrusted := newTestTLSMaterial(t, "localhost")
	proxy := startTestTLSProxy(t, testPostgresTarget(t, databaseURL), untrusted.serverCert)
	config := testDatabaseTLSConfig(t, DatabaseSSLModeVerifyFull, trusted.caPEM)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	pool, err := OpenWithTLS(ctx, postgresProxyURL(t, databaseURL, proxy), config, DefaultDatabasePoolConfig())
	if err == nil {
		pool.Close()
		t.Fatal("OpenWithTLS() accepted an untrusted PostgreSQL certificate")
	}
}
