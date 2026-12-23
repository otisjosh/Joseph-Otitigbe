package security

import (
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"testing"
)

func TestDirectClientIPCanonicalization(t *testing.T) {
	tests := []struct {
		name string
		raw  string
		want string
	}{
		{"ipv4 with port", "192.0.2.1:1234", "192.0.2.1"},
		{"ipv4 without port", "192.0.2.1", "192.0.2.1"},
		{"ipv6 with brackets and port", "[2001:db8::1]:443", "2001:db8::1"},
		{"ipv6 without port", "2001:db8::1", "2001:db8::1"},
		{"bracketed ipv6 without port", "[2001:db8::1]", "2001:db8::1"},
		{"ipv4 mapped ipv6", "::ffff:192.0.2.1", "192.0.2.1"},
		{"zone rejected", "fe80::1%eth0", "unknown"},
		{"hostname rejected", "proxy.internal:443", "unknown"},
		{"invalid port rejected", "192.0.2.1:not-a-port", "unknown"},
		{"empty", "", "unknown"},
		{"malformed", "not-an-address", "unknown"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			got := DirectClientIP(test.raw)
			if got.String() != test.want {
				t.Fatalf("DirectClientIP(%q) = %q, want %q", test.raw, got.String(), test.want)
			}
			if test.want == "unknown" && !got.IsUnknown() {
				t.Fatal("unknown identity did not report IsUnknown")
			}
			if test.want != "unknown" && got.IsUnknown() {
				t.Fatal("valid identity reported IsUnknown")
			}
		})
	}
	if !(ClientIP{}).IsUnknown() || (ClientIP{}).String() != "unknown" {
		t.Fatal("zero ClientIP is not the documented unknown identity")
	}
}

func TestClientIPResolverIgnoresForwardingFromUntrustedPeer(t *testing.T) {
	resolver := testClientIPResolver(t, "10.0.0.0/24")
	req := httptest.NewRequest(http.MethodGet, "/records", nil)
	req.RemoteAddr = "198.51.100.10:1234"
	req.Header.Set("X-Forwarded-For", "203.0.113.9")
	req.Header.Set("X-Forwarded-Proto", "https")
	req.Header.Set("Forwarded", "for=203.0.113.9")
	req.Header.Set("X-Real-IP", "203.0.113.9")

	if got := resolver.Resolve(req).String(); got != "198.51.100.10" {
		t.Fatalf("Resolve() = %q, want direct peer", got)
	}
	if resolver.IsTrustedPeer(req) {
		t.Fatal("untrusted peer was reported as trusted")
	}
	if proto, ok := resolver.ForwardedProto(req); ok {
		t.Fatalf("ForwardedProto() = %q, true for untrusted peer", proto)
	}
}

func TestClientIPResolverTrustedXFF(t *testing.T) {
	resolver := testClientIPResolver(t, "10.0.0.0/24", "2001:db8:10::/48")
	tests := []struct {
		name       string
		remoteAddr string
		xff        []string
		want       string
	}{
		{"single ipv4 client", "10.0.0.9:1234", []string{"203.0.113.9"}, "203.0.113.9"},
		{"trusted suffix", "10.0.0.9:1234", []string{"203.0.113.9, 10.0.0.5"}, "203.0.113.9"},
		{"malformed left of result", "10.0.0.9:1234", []string{"garbage, 203.0.113.9, 10.0.0.5"}, "203.0.113.9"},
		{"malformed in trust path", "10.0.0.9:1234", []string{"203.0.113.9, garbage, 10.0.0.5"}, "10.0.0.9"},
		{"all trusted", "10.0.0.9:1234", []string{"10.0.0.5, 10.0.0.6"}, "10.0.0.9"},
		{"empty", "10.0.0.9:1234", []string{""}, "10.0.0.9"},
		{"no header", "10.0.0.9:1234", nil, "10.0.0.9"},
		{"ipv6 client", "[2001:db8:10::9]:1234", []string{"2001:db8:1::7"}, "2001:db8:1::7"},
		{"ipv6 mapped client", "10.0.0.9:1234", []string{"::ffff:203.0.113.9"}, "203.0.113.9"},
		{"client with port", "10.0.0.9:1234", []string{"[2001:db8:1::7]:443"}, "2001:db8:1::7"},
		{"multiple header fields", "10.0.0.9:1234", []string{"203.0.113.9", "10.0.0.5"}, "203.0.113.9"},
		{"more than 32 trusted entries", "10.0.0.9:1234", []string{strings.TrimSuffix(strings.Repeat("10.0.0.5,", 33), ",")}, "10.0.0.9"},
		{"single oversized field with valid rightmost client", "10.0.0.9:1234", []string{strings.Repeat("a", maxForwardedForHeaderBytes) + ",203.0.113.9"}, "10.0.0.9"},
		{"multiple fields combined oversized", "10.0.0.9:1234", []string{strings.Repeat("a", maxForwardedForHeaderBytes-len("203.0.113.9")+1), "203.0.113.9"}, "10.0.0.9"},
		{"multiple fields exceed limit after separator", "10.0.0.9:1234", []string{strings.Repeat("a", maxForwardedForHeaderBytes-len("203.0.113.9")), "203.0.113.9"}, "10.0.0.9"},
		{"valid header within limit", "10.0.0.9:1234", []string{strings.Repeat(" ", maxForwardedForHeaderBytes/2) + "203.0.113.9, 10.0.0.5"}, "203.0.113.9"},
		{"malformed left entries within limit", "10.0.0.9:1234", []string{"garbage, not-an-ip, 203.0.113.9, 10.0.0.5"}, "203.0.113.9"},
		{"oversized token", "10.0.0.9:1234", []string{strings.Repeat("a", maxForwardedForHeaderBytes+1)}, "10.0.0.9"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, "/records", nil)
			req.RemoteAddr = test.remoteAddr
			for _, value := range test.xff {
				req.Header.Add("X-Forwarded-For", value)
			}
			if got := resolver.Resolve(req).String(); got != test.want {
				t.Fatalf("Resolve() = %q, want %q", got, test.want)
			}
		})
	}
}

func TestForwardedForHeaderBytesCountsFieldsAndSeparators(t *testing.T) {
	tests := []struct {
		name   string
		values []string
		want   int
	}{
		{"no fields", nil, 0},
		{"one field", []string{"abc"}, 3},
		{"two fields", []string{"abc", "de"}, 6},
		{"empty fields", []string{"", ""}, 1},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if got := forwardedForHeaderBytes(test.values); got != test.want {
				t.Fatalf("forwardedForHeaderBytes(%v) = %d, want %d", test.values, got, test.want)
			}
		})
	}
}

func TestForwardedProtoStrict(t *testing.T) {
	resolver := testClientIPResolver(t, "10.0.0.0/24")
	tests := []struct {
		name       string
		remoteAddr string
		values     []string
		wantProto  string
		wantOK     bool
	}{
		{"https", "10.0.0.9:1234", []string{"https"}, "https", true},
		{"uppercase", "10.0.0.9:1234", []string{"HTTPS"}, "https", true},
		{"surrounding whitespace", "10.0.0.9:1234", []string{"  https  "}, "https", true},
		{"http", "10.0.0.9:1234", []string{"http"}, "http", true},
		{"comma list", "10.0.0.9:1234", []string{"https,http"}, "", false},
		{"multiple fields", "10.0.0.9:1234", []string{"https", "http"}, "", false},
		{"internal whitespace", "10.0.0.9:1234", []string{"https http"}, "", false},
		{"invalid token", "10.0.0.9:1234", []string{"https;"}, "", false},
		{"empty", "10.0.0.9:1234", []string{""}, "", false},
		{"missing", "10.0.0.9:1234", nil, "", false},
		{"untrusted peer", "198.51.100.9:1234", []string{"https"}, "", false},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, "/records", nil)
			req.RemoteAddr = test.remoteAddr
			for _, value := range test.values {
				req.Header.Add("X-Forwarded-Proto", value)
			}
			proto, ok := resolver.ForwardedProto(req)
			if proto != test.wantProto || ok != test.wantOK {
				t.Fatalf("ForwardedProto() = %q, %v; want %q, %v", proto, ok, test.wantProto, test.wantOK)
			}
		})
	}
}

func TestRequestIsSecureUsesStrictForwardedProto(t *testing.T) {
	resolver := testClientIPResolver(t, "10.0.0.0/24")
	tests := []struct {
		name   string
		remote string
		values []string
		want   bool
	}{
		{"trusted https", "10.0.0.9:1234", []string{"https"}, true},
		{"trusted http", "10.0.0.9:1234", []string{"http"}, false},
		{"ambiguous", "10.0.0.9:1234", []string{"https,http"}, false},
		{"multiple fields", "10.0.0.9:1234", []string{"https", "https"}, false},
		{"untrusted", "198.51.100.9:1234", []string{"https"}, false},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, "/records", nil)
			req.RemoteAddr = test.remote
			for _, value := range test.values {
				req.Header.Add("X-Forwarded-Proto", value)
			}
			if got := requestIsSecure(req, resolver); got != test.want {
				t.Fatalf("requestIsSecure() = %v, want %v", got, test.want)
			}
		})
	}
}

func TestHTTPSMiddlewareRejectsAmbiguousForwardedProto(t *testing.T) {
	config := testHTTPSConfig(t)
	handler := RequireHTTPS(config, http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		t.Fatal("ambiguous protocol reached handler")
	}))

	request := httptest.NewRequest(http.MethodGet, "/records", nil)
	request.RemoteAddr = "192.0.2.10:1234"
	request.Header.Add("X-Forwarded-Proto", "https")
	request.Header.Add("X-Forwarded-Proto", "http")
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	if response.Code != http.StatusPermanentRedirect {
		t.Fatalf("ambiguous XFP GET status = %d, want 308", response.Code)
	}

	post := httptest.NewRequest(http.MethodPost, "/records", strings.NewReader("{}"))
	post.RemoteAddr = "192.0.2.10:1234"
	post.Header.Set("X-Forwarded-Proto", "https,http")
	postResponse := httptest.NewRecorder()
	handler.ServeHTTP(postResponse, post)
	if postResponse.Code != http.StatusBadRequest {
		t.Fatalf("ambiguous XFP POST status = %d, want 400", postResponse.Code)
	}

	headers := Headers(config, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}))
	secure := httptest.NewRequest(http.MethodGet, "/", nil)
	secure.RemoteAddr = "192.0.2.10:1234"
	secure.Header.Set("X-Forwarded-Proto", "https")
	secureResponse := httptest.NewRecorder()
	headers.ServeHTTP(secureResponse, secure)
	if got := secureResponse.Header().Get("Strict-Transport-Security"); got == "" {
		t.Fatal("single trusted https did not produce HSTS")
	}

	ambiguous := httptest.NewRequest(http.MethodGet, "/", nil)
	ambiguous.RemoteAddr = "192.0.2.10:1234"
	ambiguous.Header.Set("X-Forwarded-Proto", "https,http")
	ambiguousResponse := httptest.NewRecorder()
	headers.ServeHTTP(ambiguousResponse, ambiguous)
	if got := ambiguousResponse.Header().Get("Strict-Transport-Security"); got != "" {
		t.Fatalf("ambiguous XFP produced HSTS: %q", got)
	}
}

func TestLoadHTTPSConfigRejectsUniversalAndNormalizesMappedCIDRs(t *testing.T) {
	values := map[string]string{"ATLAS_TRUSTED_PROXY_CIDRS": "0.0.0.0/0"}
	if _, err := LoadHTTPSConfig(func(key string) string { return values[key] }); err == nil || err.Error() != "ATLAS_TRUSTED_PROXY_CIDRS must not trust every address" {
		t.Fatalf("universal IPv4 error = %v", err)
	}
	values["ATLAS_TRUSTED_PROXY_CIDRS"] = "::/0"
	if _, err := LoadHTTPSConfig(func(key string) string { return values[key] }); err == nil || err.Error() != "ATLAS_TRUSTED_PROXY_CIDRS must not trust every address" {
		t.Fatalf("universal IPv6 error = %v", err)
	}
	values["ATLAS_TRUSTED_PROXY_CIDRS"] = "::ffff:0:0/96"
	if _, err := LoadHTTPSConfig(func(key string) string { return values[key] }); err == nil || err.Error() != "ATLAS_TRUSTED_PROXY_CIDRS must not trust every address" {
		t.Fatalf("universal mapped IPv4 error = %v", err)
	}

	values["ATLAS_TRUSTED_PROXY_CIDRS"] = "::ffff:192.0.2.0/120"
	config, err := LoadHTTPSConfig(func(key string) string { return values[key] })
	if err != nil {
		t.Fatalf("mapped prefix error = %v", err)
	}
	if len(config.TrustedProxies) != 1 || config.TrustedProxies[0].String() != "192.0.2.0/24" {
		t.Fatalf("normalized prefixes = %v", config.TrustedProxies)
	}
	req := httptest.NewRequest(http.MethodGet, "/records", nil)
	req.RemoteAddr = "192.0.2.10:1234"
	if !config.ClientIPResolver().IsTrustedPeer(req) {
		t.Fatal("normalized mapped prefix did not trust IPv4 peer")
	}
}

func TestHTTPSConfigBuildsResolverFromTrustedProxiesWhenDirect(t *testing.T) {
	config := HTTPSConfig{TrustedProxies: []netip.Prefix{mustPrefix(t, "10.0.0.0/24")}}
	req := httptest.NewRequest(http.MethodGet, "/records", nil)
	req.RemoteAddr = "10.0.0.9:1234"
	if !config.ClientIPResolver().IsTrustedPeer(req) {
		t.Fatal("direct HTTPSConfig did not build a trusted resolver")
	}
}

func TestHTTPSConfigSharesOneResolver(t *testing.T) {
	values := map[string]string{"ATLAS_TRUSTED_PROXY_CIDRS": "10.0.0.0/24"}
	config, err := LoadHTTPSConfig(func(key string) string { return values[key] })
	if err != nil {
		t.Fatal(err)
	}
	if config.ClientIPResolver() != config.ClientIPResolver() {
		t.Fatal("HTTPSConfig did not retain one resolver instance")
	}
	if config.ClientIPResolver() == directClientIPResolver {
		t.Fatal("configured HTTPSConfig returned the direct fallback resolver")
	}
}

func testClientIPResolver(t *testing.T, cidrs ...string) *ClientIPResolver {
	t.Helper()
	prefixes := make([]netip.Prefix, 0, len(cidrs))
	for _, cidr := range cidrs {
		prefixes = append(prefixes, mustPrefix(t, cidr))
	}
	return NewClientIPResolver(prefixes)
}

func FuzzResolve(f *testing.F) {
	f.Add("10.0.0.9:1234", "203.0.113.9, 10.0.0.5")
	f.Add("198.51.100.9:1234", "garbage, 203.0.113.9")
	f.Add("[2001:db8:10::9]:1234", "2001:db8:1::7")
	f.Fuzz(func(t *testing.T, remoteAddr, xff string) {
		resolver := NewClientIPResolver([]netip.Prefix{mustPrefix(t, "10.0.0.0/24")})
		req := httptest.NewRequest(http.MethodGet, "/records", nil)
		req.RemoteAddr = remoteAddr
		req.Header.Set("X-Forwarded-For", xff)
		got := resolver.Resolve(req)
		if got.String() == "" {
			t.Fatal("resolved identity is empty")
		}
		if !got.IsUnknown() {
			if _, err := netip.ParseAddr(got.String()); err != nil {
				t.Fatalf("resolved identity is not canonical IP: %q", got.String())
			}
		}
	})
}
