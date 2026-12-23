package webhooks

import (
	"errors"
	"strings"
	"testing"
	"time"
)

func TestWorkerConfigDefaultsAndValidOverrides(t *testing.T) {
	config, err := LoadWorkerConfig(func(string) string { return "" })
	if err != nil {
		t.Fatalf("LoadWorkerConfig(defaults) error = %v", err)
	}
	if config != DefaultWorkerConfig() {
		t.Fatalf("default config = %+v, want %+v", config, DefaultWorkerConfig())
	}

	values := map[string]string{
		"ATLAS_WEBHOOK_POLL_INTERVAL":    "250ms",
		"ATLAS_WEBHOOK_SHUTDOWN_TIMEOUT": "2s",
		"ATLAS_WEBHOOK_LEASE_DURATION":   "1m",
	}
	config, err = LoadWorkerConfig(func(key string) string { return values[key] })
	if err != nil {
		t.Fatalf("LoadWorkerConfig(valid) error = %v", err)
	}
	if config.PollInterval != 250*time.Millisecond || config.ShutdownTimeout != 2*time.Second || config.LeaseDuration != time.Minute {
		t.Fatalf("valid config = %+v", config)
	}
}

func TestWorkerConfigRejectsInvalidAndInconsistentValues(t *testing.T) {
	tests := []struct {
		name  string
		key   string
		value string
	}{
		{name: "invalid duration", key: "ATLAS_WEBHOOK_POLL_INTERVAL", value: "soon"},
		{name: "poll too low", key: "ATLAS_WEBHOOK_POLL_INTERVAL", value: "99ms"},
		{name: "poll too high", key: "ATLAS_WEBHOOK_POLL_INTERVAL", value: "2m"},
		{name: "shutdown too low", key: "ATLAS_WEBHOOK_SHUTDOWN_TIMEOUT", value: "999ms"},
		{name: "shutdown too high", key: "ATLAS_WEBHOOK_SHUTDOWN_TIMEOUT", value: "6m"},
		{name: "lease too low", key: "ATLAS_WEBHOOK_LEASE_DURATION", value: "29s"},
		{name: "lease too high", key: "ATLAS_WEBHOOK_LEASE_DURATION", value: "2h"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := LoadWorkerConfig(func(key string) string {
				if key == tt.key {
					return tt.value
				}
				return ""
			})
			if err == nil {
				t.Fatal("LoadWorkerConfig() error = nil, want error")
			}
			if !IsWorkerConfigError(err) {
				t.Fatalf("error = %v, want worker configuration error", err)
			}
		})
	}

	_, err := LoadWorkerConfig(func(key string) string {
		switch key {
		case "ATLAS_WEBHOOK_LEASE_DURATION":
			return "30s"
		case "ATLAS_WEBHOOK_SHUTDOWN_TIMEOUT":
			return "1m"
		default:
			return ""
		}
	})
	if err == nil || !IsWorkerConfigError(err) {
		t.Fatalf("inconsistent lease/shutdown error = %v, want worker configuration error", err)
	}

	config := DefaultWorkerConfig()
	config.PollInterval = 50 * time.Millisecond
	if err := config.Validate(); err == nil || !strings.Contains(err.Error(), "ATLAS_WEBHOOK_POLL_INTERVAL") {
		t.Fatalf("Validate() error = %v, want poll interval error", err)
	}
	if _, err := NewWorkerWithConfig(&fakeWorkerStore{}, nil, nil, config); err == nil {
		t.Fatal("NewWorkerWithConfig() error = nil, want validation error")
	}
}

func TestWorkerConfigErrorSupportsErrorsIs(t *testing.T) {
	_, err := LoadWorkerConfig(func(key string) string {
		if key == "ATLAS_WEBHOOK_POLL_INTERVAL" {
			return "invalid"
		}
		return ""
	})
	if err == nil || !errors.Is(err, ErrWorkerConfig) {
		t.Fatalf("error = %v, want ErrWorkerConfig", err)
	}
}
