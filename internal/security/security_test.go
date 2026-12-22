package security

import (
	"crypto/tls"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"strings"
	"testing"
)

func TestLoadHTTPSConfig(t *testing.T) {
	tests := []struct {
		name    string
		values  map[string]string
		wantErr string
		require bool
		trusted int
	}{
		{name: "default disabled"},
		{name: "explicitly disabled", values: map[string]string{"ATLAS_REQUIRE_HTTPS": "false"}},
		{name: "invalid boolean", values: map[string]string{"ATLAS_REQUIRE_HTTPS": "yes"}, wantErr: "ATLAS_REQUIRE_HTTPS must be true or false"},
		{name: "missing public URL", values: map[string]string{"ATLAS_REQUIRE_HTTPS": "true"}, wantErr: "ATLAS_PUBLIC_URL is required when ATLAS_REQUIRE_HTTPS is enabled"},
		{name: "HTTP public URL", values: map[string]string{"ATLAS_REQUIRE_HTTPS": "true", "ATLAS_PUBLIC_URL": "http://atlas.example.test"}, wantErr: "ATLAS_PUBLIC_URL must be an https origin without credentials, path, query, or fragment"},
		{name: "URL with path", values: map[string]string{"ATLAS_REQUIRE_HTTPS": "true", "ATLAS_PUBLIC_URL": "https://atlas.example.test/admin"}, wantErr: "ATLAS_PUBLIC_URL must be an https origin without credentials, path, query, or fragment"},
		{name: "URL with credentials", values: map[string]string{"ATLAS_REQUIRE_HTTPS": "true", "ATLAS_PUBLIC_URL": "https://user:pass@atlas.example.test"}, wantErr: "ATLAS_PUBLIC_URL must be an https origin without credentials, path, query, or fragment"},
		{name: "valid", values: map[string]string{"ATLAS_REQUIRE_HTTPS": "true", "ATLAS_PUBLIC_URL": "https://atlas.example.test/"}, require: true},
		{name: "invalid trusted proxy", values: map[string]string{"ATLAS_TRUSTED_PROXY_CIDRS": "not-a-network"}, wantErr: "ATLAS_TRUSTED_PROXY_CIDRS must be a comma-separated list of IP networks"},
		{name: "empty trusted proxy entry", values: map[string]string{"ATLAS_TRUSTED_PROXY_CIDRS": "192.0.2.0/24,"}, wantErr: "ATLAS_TRUSTED_PROXY_CIDRS must not contain empty entries"},
		{name: "trusted proxies with HTTPS disabled", values: map[string]string{"ATLAS_TRUSTED_PROXY_CIDRS": "192.0.2.0/24, 2001:db8::/32"}, trusted: 2},
		{name: "trusted proxy with HTTPS enabled", values: map[string]string{"ATLAS_REQUIRE_HTTPS": "true", "ATLAS_PUBLIC_URL": "https://atlas.example.test", "ATLAS_TRUSTED_PROXY_CIDRS": "192.0.2.0/24"}, require: true, trusted: 1},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			config, err := LoadHTTPSConfig(func(key string) string { return test.values[key] })
			if test.wantErr != "" {
				if err == nil || err.Error() != test.wantErr {
					t.Fatalf("error = %v, want %q", err, test.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if config.Require != test.require {
				t.Fatalf("Require = %v, want %v", config.Require, test.require)
			}
			if test.require && (config.PublicURL == nil || config.PublicURL.String() != "https://atlas.example.test") {
				t.Fatalf("PublicURL = %v", config.PublicURL)
			}
			if len(config.TrustedProxies) != test.trusted {
				t.Fatalf("TrustedProxies = %d, want %d", len(config.TrustedProxies), test.trusted)
			}
		})
	}
}

func TestRequireHTTPSRedirectsSafeRequests(t *testing.T) {
	handler := RequireHTTPS(testHTTPSConfig(t), http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		t.Fatal("handler should not run for an insecure request")
	}))

	request := httptest.NewRequest(http.MethodGet, "/admin/records?q=ada", nil)
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)

	if response.Code != http.StatusPermanentRedirect {
		t.Fatalf("status = %d, want 308", response.Code)
	}
	if got := response.Header().Get("Location"); got != "https://atlas.example.test/admin/records?q=ada" {
		t.Fatalf("Location = %q", got)
	}
}

func TestRequireHTTPSRejectsUnsafeRequests(t *testing.T) {
	handler := RequireHTTPS(testHTTPSConfig(t), http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		t.Fatal("handler should not run for an insecure request")
	}))

	request := httptest.NewRequest(http.MethodPost, "/records", strings.NewReader("{}"))
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)

	if response.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400", response.Code)
	}
	var body struct {
		Error struct {
			Code string `json:"code"`
		} `json:"error"`
	}
	if err := json.NewDecoder(response.Body).Decode(&body); err != nil {
		t.Fatal(err)
	}
	if body.Error.Code != "https_required" {
		t.Fatalf("code = %q", body.Error.Code)
	}
}

func TestRequireHTTPSSkipsSecureAndHealthRequests(t *testing.T) {
	called := 0
	handler := RequireHTTPS(testHTTPSConfig(t), http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		called++
		w.WriteHeader(http.StatusNoContent)
	}))

	for _, test := range []struct {
		name       string
		target     string
		tls        bool
		proto      string
		remoteAddr string
	}{
		{name: "TLS", target: "/records", tls: true},
		{name: "forwarded proto from trusted proxy", target: "/records", proto: "https", remoteAddr: "192.0.2.10:1234"},
		{name: "health", target: "/healthz"},
		{name: "readiness", target: "/readyz"},
	} {
		t.Run(test.name, func(t *testing.T) {
			request := httptest.NewRequest(http.MethodGet, test.target, nil)
			if test.tls {
				request.TLS = &tls.ConnectionState{}
			}
			if test.remoteAddr != "" {
				request.RemoteAddr = test.remoteAddr
			}
			if test.proto != "" {
				request.Header.Set("X-Forwarded-Proto", test.proto)
			}
			response := httptest.NewRecorder()
			handler.ServeHTTP(response, request)
			if response.Code != http.StatusNoContent {
				t.Fatalf("status = %d, want 204", response.Code)
			}
		})
	}
	if called != 4 {
		t.Fatalf("next called %d times, want 4", called)
	}
}

func TestRequireHTTPSIgnoresForwardedProtoFromUntrustedPeer(t *testing.T) {
	handler := RequireHTTPS(testHTTPSConfig(t), http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		t.Fatal("handler should not run for an insecure request")
	}))

	request := httptest.NewRequest(http.MethodGet, "/records", nil)
	request.RemoteAddr = "198.51.100.10:1234"
	request.Header.Set("X-Forwarded-Proto", "https")
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)

	if response.Code != http.StatusPermanentRedirect {
		t.Fatalf("status = %d, want 308", response.Code)
	}
}

func TestHeaders(t *testing.T) {
	handler := Headers(testHTTPSConfig(t), http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}))

	request := httptest.NewRequest(http.MethodGet, "/", nil)
	request.RemoteAddr = "192.0.2.10:1234"
	request.Header.Set("X-Forwarded-Proto", "https")
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)

	for header, want := range map[string]string{
		"X-Content-Type-Options":       "nosniff",
		"Referrer-Policy":              "no-referrer",
		"X-Frame-Options":              "DENY",
		"Cross-Origin-Opener-Policy":   "same-origin",
		"Cross-Origin-Resource-Policy": "same-origin",
		"Strict-Transport-Security":    "max-age=31536000; includeSubDomains",
	} {
		if got := response.Header().Get(header); got != want {
			t.Fatalf("%s = %q, want %q", header, got, want)
		}
	}
	if got := response.Header().Get("Permissions-Policy"); !strings.Contains(got, "camera=()") {
		t.Fatalf("Permissions-Policy = %q", got)
	}
}

func TestHeadersOmitsHSTSForPlainHTTP(t *testing.T) {
	handler := Headers(HTTPSConfig{}, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}))
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/", nil))
	if got := response.Header().Get("Strict-Transport-Security"); got != "" {
		t.Fatalf("HSTS = %q, want empty", got)
	}
}

func TestHeadersIgnoresUntrustedForwardedProto(t *testing.T) {
	handler := Headers(testHTTPSConfig(t), http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}))

	request := httptest.NewRequest(http.MethodGet, "/", nil)
	request.RemoteAddr = "198.51.100.10:1234"
	request.Header.Set("X-Forwarded-Proto", "https")
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)

	if got := response.Header().Get("Strict-Transport-Security"); got != "" {
		t.Fatalf("HSTS = %q, want empty for an untrusted peer", got)
	}
}

func testHTTPSConfig(t *testing.T) HTTPSConfig {
	t.Helper()
	trusted := []netip.Prefix{mustPrefix(t, "192.0.2.0/24")}
	return HTTPSConfig{
		Require:        true,
		PublicURL:      mustURL(t, "https://atlas.example.test"),
		TrustedProxies: trusted,
		clientIP:       NewClientIPResolver(trusted),
	}
}

func mustPrefix(t *testing.T, raw string) netip.Prefix {
	t.Helper()
	prefix, err := netip.ParsePrefix(raw)
	if err != nil {
		t.Fatal(err)
	}
	return prefix
}

func mustURL(t *testing.T, raw string) *url.URL {
	t.Helper()
	parsed, err := url.Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	return parsed
}
