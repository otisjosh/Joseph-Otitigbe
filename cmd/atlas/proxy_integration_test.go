package main

import (
	"io"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"testing"

	"github.com/otisjosh/Joseph-Otitigbe/internal/auth"
	"github.com/otisjosh/Joseph-Otitigbe/internal/postgres"
	"github.com/otisjosh/Joseph-Otitigbe/internal/ratelimit"
	"github.com/otisjosh/Joseph-Otitigbe/internal/security"
)

func TestReverseProxyClientIdentityIsSharedAcrossHTTPSAndRateLimit(t *testing.T) {
	values := map[string]string{
		"ATLAS_TRUSTED_PROXY_CIDRS": "127.0.0.1/32",
		"ATLAS_REQUIRE_HTTPS":       "true",
		"ATLAS_PUBLIC_URL":          "https://atlas.example.test",
	}
	httpsConfig, err := security.LoadHTTPSConfig(func(key string) string { return values[key] })
	if err != nil {
		t.Fatal(err)
	}
	limitConfig := ratelimit.DefaultConfig()
	limitConfig.RequestsPerIP = 1
	limitConfig.RequestsPerAPIKey = 0
	limiter, err := ratelimit.New(limitConfig)
	if err != nil {
		t.Fatal(err)
	}
	resolver := httpsConfig.ClientIPResolver()
	authHandler := auth.MiddlewareWithLimiterAndAuditorAndClientIP(
		postgres.NewKeyStore(nil),
		http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusNoContent)
		}),
		limiter,
		nil,
		resolver,
	)
	backend := httptest.NewServer(security.Headers(httpsConfig, security.RequireHTTPS(httpsConfig, authHandler)))
	defer backend.Close()

	target, err := url.Parse(backend.URL)
	if err != nil {
		t.Fatal(err)
	}
	proxy := httputil.NewSingleHostReverseProxy(target)
	originalDirector := proxy.Director
	proxy.Director = func(req *http.Request) {
		originalDirector(req)
		req.Header.Set("X-Forwarded-For", "203.0.113.7")
		req.Header.Set("X-Forwarded-Proto", "https")
	}
	front := httptest.NewServer(proxy)
	defer front.Close()

	request := func() *http.Response {
		t.Helper()
		req, err := http.NewRequest(http.MethodGet, front.URL+"/records", nil)
		if err != nil {
			t.Fatal(err)
		}
		response, err := front.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = io.Copy(io.Discard, response.Body)
		_ = response.Body.Close()
		return response
	}

	first := request()
	if first.StatusCode != http.StatusUnauthorized {
		t.Fatalf("first status = %d, want 401", first.StatusCode)
	}
	if first.Header.Get("Strict-Transport-Security") == "" {
		t.Fatal("shared HTTPS resolver did not produce HSTS for trusted proxy")
	}
	second := request()
	if second.StatusCode != http.StatusTooManyRequests {
		t.Fatalf("second status = %d, want shared resolved client bucket 429", second.StatusCode)
	}
	if second.Header.Get("RateLimit-Limit") != "1" {
		t.Fatalf("RateLimit-Limit = %q, want 1", second.Header.Get("RateLimit-Limit"))
	}
}
