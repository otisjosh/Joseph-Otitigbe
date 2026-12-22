package security

import (
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
)

type HTTPSConfig struct {
	Require        bool
	PublicURL      *url.URL
	TrustedProxies []*net.IPNet
}

func LoadHTTPSConfig(getenv func(string) string) (HTTPSConfig, error) {
	trustedProxies, err := parseTrustedProxies(getenv("ATLAS_TRUSTED_PROXY_CIDRS"))
	if err != nil {
		return HTTPSConfig{}, err
	}
	raw := strings.TrimSpace(getenv("ATLAS_REQUIRE_HTTPS"))
	if raw == "" {
		return HTTPSConfig{TrustedProxies: trustedProxies}, nil
	}
	require, err := strconv.ParseBool(raw)
	if err != nil {
		return HTTPSConfig{}, errors.New("ATLAS_REQUIRE_HTTPS must be true or false")
	}
	if !require {
		return HTTPSConfig{TrustedProxies: trustedProxies}, nil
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
	return HTTPSConfig{Require: true, PublicURL: publicURL, TrustedProxies: trustedProxies}, nil
}

func parseTrustedProxies(raw string) ([]*net.IPNet, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil, nil
	}
	networks := make([]*net.IPNet, 0, strings.Count(raw, ",")+1)
	for _, value := range strings.Split(raw, ",") {
		value = strings.TrimSpace(value)
		if value == "" {
			return nil, errors.New("ATLAS_TRUSTED_PROXY_CIDRS must not contain empty entries")
		}
		_, network, err := net.ParseCIDR(value)
		if err != nil {
			return nil, errors.New("ATLAS_TRUSTED_PROXY_CIDRS must be a comma-separated list of IP networks")
		}
		networks = append(networks, network)
	}
	return networks, nil
}

func RequireHTTPS(config HTTPSConfig, next http.Handler) http.Handler {
	if !config.Require {
		return next
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/healthz" || r.URL.Path == "/readyz" || requestIsSecure(r, config.TrustedProxies) {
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
		if requestIsSecure(r, config.TrustedProxies) {
			w.Header().Set("Strict-Transport-Security", "max-age=31536000; includeSubDomains")
		}
		next.ServeHTTP(w, r)
	})
}

func requestIsSecure(r *http.Request, trustedProxies []*net.IPNet) bool {
	if r.TLS != nil {
		return true
	}
	if !requestFromTrustedProxy(r, trustedProxies) {
		return false
	}
	proto := strings.TrimSpace(strings.Split(r.Header.Get("X-Forwarded-Proto"), ",")[0])
	return strings.EqualFold(proto, "https")
}

func requestFromTrustedProxy(r *http.Request, trustedProxies []*net.IPNet) bool {
	if len(trustedProxies) == 0 {
		return false
	}
	host := strings.TrimSpace(r.RemoteAddr)
	if parsedHost, _, err := net.SplitHostPort(host); err == nil {
		host = parsedHost
	}
	ip := net.ParseIP(host)
	if ip == nil {
		return false
	}
	for _, network := range trustedProxies {
		if network.Contains(ip) {
			return true
		}
	}
	return false
}
