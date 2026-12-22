package adminui

import (
	"errors"
	"io/fs"
	"mime"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

const (
	defaultDir = "web/dist"
	indexName  = "index.html"

	contentSecurityPolicy = "default-src 'self'; script-src 'self'; style-src 'self'; img-src 'self' data:; font-src 'self'; connect-src 'self'; object-src 'none'; base-uri 'none'; frame-ancestors 'none'; form-action 'self'"
)

type Handler struct {
	dir string
}

func NewHandler(dir string) http.Handler {
	if strings.TrimSpace(dir) == "" {
		dir = defaultDir
	}
	return &Handler{dir: dir}
}

func (h *Handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	setSecurityHeaders(w)

	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		w.Header().Set("Allow", "GET, HEAD")
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}

	relative := strings.TrimPrefix(r.URL.Path, "/admin/")
	if r.URL.Path == "/admin" {
		relative = ""
	}
	relative = strings.TrimSuffix(relative, "/")
	if relative == "" {
		relative = indexName
	}

	if !fs.ValidPath(relative) || strings.ContainsAny(relative, "\\\x00") {
		http.NotFound(w, r)
		return
	}

	if relative != indexName {
		if served := h.serveFile(w, r, relative); served {
			return
		}
		if !isDashboardRoute(relative) {
			http.NotFound(w, r)
			return
		}
	}

	if err := h.serveIndex(w, r); err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			http.Error(w, "dashboard assets are not installed", http.StatusServiceUnavailable)
			return
		}
		http.Error(w, "dashboard is temporarily unavailable", http.StatusInternalServerError)
	}
}

func (h *Handler) serveFile(w http.ResponseWriter, r *http.Request, relative string) bool {
	full := filepath.Join(h.dir, filepath.FromSlash(relative))
	rel, err := filepath.Rel(h.dir, full)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return false
	}
	info, err := os.Lstat(full)
	if err != nil || !info.Mode().IsRegular() {
		return false
	}
	file, err := os.Open(full)
	if err != nil {
		return false
	}
	defer file.Close()

	if contentType := mime.TypeByExtension(filepath.Ext(relative)); contentType != "" {
		w.Header().Set("Content-Type", contentType)
	}
	if strings.HasPrefix(relative, "assets/") {
		w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
	} else {
		w.Header().Set("Cache-Control", "no-cache")
	}
	http.ServeContent(w, r, filepath.Base(relative), info.ModTime(), file)
	return true
}

func (h *Handler) serveIndex(w http.ResponseWriter, r *http.Request) error {
	full := filepath.Join(h.dir, indexName)
	info, err := os.Lstat(full)
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() {
		return fs.ErrNotExist
	}
	file, err := os.Open(full)
	if err != nil {
		return err
	}
	defer file.Close()

	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	http.ServeContent(w, r, indexName, info.ModTime(), file)
	return nil
}

func isDashboardRoute(relative string) bool {
	parts := strings.Split(relative, "/")
	switch parts[0] {
	case "login", "keys", "audit":
		return len(parts) == 1
	case "records", "webhooks":
		return len(parts) == 1 || (len(parts) == 2 && positiveInteger(parts[1]))
	default:
		return false
	}
}

func positiveInteger(value string) bool {
	id, err := strconv.ParseInt(value, 10, 64)
	return err == nil && id > 0 && strconv.FormatInt(id, 10) == value
}

func setSecurityHeaders(w http.ResponseWriter) {
	w.Header().Set("Content-Security-Policy", contentSecurityPolicy)
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("X-Frame-Options", "DENY")
	w.Header().Set("Referrer-Policy", "no-referrer")
	w.Header().Set("Permissions-Policy", "camera=(), microphone=(), geolocation=(), payment=(), usb=()")
	w.Header().Set("Cross-Origin-Opener-Policy", "same-origin")
	w.Header().Set("Cross-Origin-Resource-Policy", "same-origin")
}
