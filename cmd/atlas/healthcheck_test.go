package main

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestLoadHealthcheckURLDefaultsAndReadsEnvironment(t *testing.T) {
	if got := loadHealthcheckURL(func(string) string { return "" }); got != defaultHealthcheckURL {
		t.Fatalf("default healthcheck URL = %q, want %q", got, defaultHealthcheckURL)
	}
	values := map[string]string{"ATLAS_HEALTHCHECK_URL": "  http://127.0.0.1:9090/readyz  "}
	if got := loadHealthcheckURL(func(key string) string { return values[key] }); got != "http://127.0.0.1:9090/readyz" {
		t.Fatalf("configured healthcheck URL = %q", got)
	}
}

func TestRunHealthcheckUsesEnvironmentURL(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer server.Close()

	values := map[string]string{"ATLAS_HEALTHCHECK_URL": server.URL}
	if err := runHealthcheck(nil, func(key string) string { return values[key] }, healthcheckClient()); err != nil {
		t.Fatalf("healthcheck with environment URL error = %v", err)
	}
}

func TestRunHealthcheckFlagOverridesEnvironmentURL(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer server.Close()

	values := map[string]string{"ATLAS_HEALTHCHECK_URL": "http://127.0.0.1:1/readyz"}
	if err := runHealthcheck([]string{"--url", server.URL}, func(key string) string { return values[key] }, healthcheckClient()); err != nil {
		t.Fatalf("healthcheck flag override error = %v", err)
	}
}

func TestRunHealthcheckAcceptsSuccessStatuses(t *testing.T) {
	for _, status := range []int{http.StatusOK, http.StatusNoContent} {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(status)
		}))
		if err := runHealthcheck([]string{"--url", server.URL}, func(string) string { return "" }, healthcheckClient()); err != nil {
			t.Fatalf("healthcheck with status %d error = %v", status, err)
		}
		server.Close()
	}
}

func TestRunHealthcheckRejectsUnhealthyStatus(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	defer server.Close()

	if err := runHealthcheck([]string{"--url", server.URL}, func(string) string { return "" }, healthcheckClient()); err == nil || err.Error() != "healthcheck returned an unhealthy status" {
		t.Fatalf("unhealthy status error = %v", err)
	}
}

func TestRunHealthcheckRejectsInvalidArguments(t *testing.T) {
	client := healthcheckClient()
	getenv := func(string) string { return "" }

	if err := runHealthcheck([]string{"--url", "://bad"}, getenv, client); err == nil || err.Error() != "healthcheck URL is invalid" {
		t.Fatalf("invalid URL error = %v", err)
	}
	if err := runHealthcheck([]string{"--url", ""}, getenv, client); err == nil || err.Error() != "healthcheck URL is required" {
		t.Fatalf("empty URL error = %v", err)
	}
	if err := runHealthcheck([]string{"extra"}, getenv, client); err == nil || err.Error() != "unexpected positional arguments" {
		t.Fatalf("positional argument error = %v", err)
	}
	if err := runHealthcheck([]string{"--unknown"}, getenv, client); err == nil {
		t.Fatal("unknown flag succeeded, want error")
	}
}

func TestRunHealthcheckDoesNotExposeTargetOnFailure(t *testing.T) {
	target := "http://user:supersecret@127.0.0.1:1/readyz"
	err := runHealthcheck([]string{"--url", target}, func(string) string { return "" }, healthcheckClient())
	if err == nil || err.Error() != "healthcheck request failed" {
		t.Fatalf("connection failure error = %v", err)
	}
	if strings.Contains(err.Error(), "supersecret") || strings.Contains(err.Error(), "127.0.0.1") {
		t.Fatalf("healthcheck error exposed target details: %v", err)
	}
}
