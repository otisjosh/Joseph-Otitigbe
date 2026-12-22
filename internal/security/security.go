package security

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"strings"
)

type HTTPSConfig struct {
	Require   bool
	PublicURL *url.URL
}

func LoadHTTPSConfig(getenv func(string) string) (HTTPSConfig, error) {
	raw := strings.TrimSpace(getenv("ATLAS_REQUIRE_HTTPS"))
	if raw == "" {
		return HTTPSConfig{}, nil
	}
	require, err := strconv.ParseBool(raw)
	if err != nil {
		return HTTPSConfig{}, errors.New("ATLAS_REQUIRE_HTTPS must be true or false")
	}
	if !require {
		return HTTPSConfig{}, nil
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
	return HTTPSConfig{Require: true, PublicURL: publicURL}, nil
}

func RequireHTTPS(config HTTPSConfig, next http.Handler) http.Handler {
	if !config.Require {
		return next
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/healthz" || r.URL.Path == "/readyz" || requestIsSecure(r) {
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

func Headers(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Referrer-Policy", "no-referrer")
		w.Header().Set("X-Frame-Options", "DENY")
		w.Header().Set("Permissions-Policy", "camera=(), microphone=(), geolocation=(), payment=(), usb=()")
		w.Header().Set("Cross-Origin-Opener-Policy", "same-origin")
		w.Header().Set("Cross-Origin-Resource-Policy", "same-origin")
		if requestIsSecure(r) {
			w.Header().Set("Strict-Transport-Security", "max-age=31536000; includeSubDomains")
		}
		next.ServeHTTP(w, r)
	})
}

func requestIsSecure(r *http.Request) bool {
	if r.TLS != nil {
		return true
	}
	proto := strings.TrimSpace(strings.Split(r.Header.Get("X-Forwarded-Proto"), ",")[0])
	return strings.EqualFold(proto, "https")
}
