package security

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
)

type HTTPSConfig struct {
	Require        bool
	PublicURL      *url.URL
	TrustedProxies []netip.Prefix
	clientIP       *ClientIPResolver
}

var directClientIPResolver = NewClientIPResolver(nil)

// ClientIPResolver returns the resolver created while loading this config. A
// config assembled directly from TrustedProxies still gets a resolver, though
// production callers use LoadHTTPSConfig so every middleware shares one.
func (c HTTPSConfig) ClientIPResolver() *ClientIPResolver {
	if c.clientIP != nil {
		return c.clientIP
	}
	if len(c.TrustedProxies) > 0 {
		return NewClientIPResolver(c.TrustedProxies)
	}
	return directClientIPResolver
}

func LoadHTTPSConfig(getenv func(string) string) (HTTPSConfig, error) {
	trustedProxies, err := parseTrustedProxies(getenv("ATLAS_TRUSTED_PROXY_CIDRS"))
	if err != nil {
		return HTTPSConfig{}, err
	}
	raw := strings.TrimSpace(getenv("ATLAS_REQUIRE_HTTPS"))
	if raw == "" {
		return HTTPSConfig{TrustedProxies: trustedProxies, clientIP: NewClientIPResolver(trustedProxies)}, nil
	}
	require, err := strconv.ParseBool(raw)
	if err != nil {
		return HTTPSConfig{}, errors.New("ATLAS_REQUIRE_HTTPS must be true or false")
	}
	if !require {
		return HTTPSConfig{TrustedProxies: trustedProxies, clientIP: NewClientIPResolver(trustedProxies)}, nil
	}

	rawURL := strings.TrimSpace(getenv("ATLAS_PUBLIC_URL"))
	if rawURL == "" {
		return HTTPSConfig{}, errors.New("ATLAS_PUBLIC_URL is required when ATLAS_REQUIRE_HTTPS is enabled")
	}
	publicURL, err := url.Parse(rawURL)
	if err != nil || publicURL.Scheme != "https" || publicURL.Host == "" || publicURL.User != nil || publicURL.RawQuery != "" || publicURL.Fragment != "" || (publicURL.Path != "" && publicURL.Path != "/") {
		return HTTPSConfig{}, errors.New("ATLAS_PUBLIC_URL must be an https origin without credentials, path, query, or fragment")
	}
	publicURL.Path = ""
	return HTTPSConfig{Require: true, PublicURL: publicURL, TrustedProxies: trustedProxies, clientIP: NewClientIPResolver(trustedProxies)}, nil
}

func RequireHTTPS(config HTTPSConfig, next http.Handler) http.Handler {
	if !config.Require {
		return next
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/healthz" || r.URL.Path == "/readyz" || requestIsSecure(r, config.ClientIPResolver()) {
			next.ServeHTTP(w, r)
			return
		}
		if (r.Method == http.MethodGet || r.Method == http.MethodHead) && config.PublicURL != nil {
			target := *config.PublicURL
			target.Path = r.URL.Path
			target.RawQuery = r.URL.RawQuery
			http.Redirect(w, r, target.String(), http.StatusPermanentRedirect)
			return
		}
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.WriteHeader(http.StatusBadRequest)
		_ = json.NewEncoder(w).Encode(map[string]any{"error": map[string]string{
			"code": "https_required", "message": "HTTPS is required",
		}})
	})
}

func Headers(config HTTPSConfig, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Referrer-Policy", "no-referrer")
		w.Header().Set("X-Frame-Options", "DENY")
		w.Header().Set("Permissions-Policy", "camera=(), microphone=(), geolocation=(), payment=(), usb=()")
		w.Header().Set("Cross-Origin-Opener-Policy", "same-origin")
		w.Header().Set("Cross-Origin-Resource-Policy", "same-origin")
		if requestIsSecure(r, config.ClientIPResolver()) {
			w.Header().Set("Strict-Transport-Security", "max-age=31536000; includeSubDomains")
		}
		next.ServeHTTP(w, r)
	})
}

func requestIsSecure(r *http.Request, resolver *ClientIPResolver) bool {
	if r.TLS != nil {
		return true
	}
	proto, ok := resolver.ForwardedProto(r)
	return ok && proto == "https"
}
