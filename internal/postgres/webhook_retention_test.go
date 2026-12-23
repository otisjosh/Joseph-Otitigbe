package postgres

import (
	"errors"
	"testing"
	"time"
)

func TestLoadWebhookRetentionConfigDefaultsAndValidation(t *testing.T) {
	config, err := LoadWebhookRetentionConfig(func(string) string { return "" })
	if err != nil {
		t.Fatalf("LoadWebhookRetentionConfig() error = %v", err)
	}
	if config != DefaultWebhookRetentionConfig() {
		t.Fatalf("default config = %+v, want %+v", config, DefaultWebhookRetentionConfig())
	}
	if config.BatchSize != 500 || config.MaxBatches != 100 || config.Timeout != 5*time.Minute {
		t.Fatalf("unexpected defaults: %+v", config)
	}

	values := map[string]string{
		"ATLAS_WEBHOOK_RETENTION_BATCH_SIZE":  "10",
		"ATLAS_WEBHOOK_RETENTION_MAX_BATCHES": "20",
		"ATLAS_WEBHOOK_RETENTION_TIMEOUT":     "30s",
	}
	config, err = LoadWebhookRetentionConfig(func(key string) string { return values[key] })
	if err != nil {
		t.Fatalf("custom LoadWebhookRetentionConfig() error = %v", err)
	}
	if config.BatchSize != 10 || config.MaxBatches != 20 || config.Timeout != 30*time.Second {
		t.Fatalf("custom config = %+v", config)
	}

	for key, value := range map[string]string{
		"ATLAS_WEBHOOK_RETENTION_BATCH_SIZE":  "501",
		"ATLAS_WEBHOOK_RETENTION_MAX_BATCHES": "1001",
		"ATLAS_WEBHOOK_RETENTION_TIMEOUT":     "2h",
	} {
		env := map[string]string{key: value}
		if _, err := LoadWebhookRetentionConfig(func(k string) string { return env[k] }); !errors.Is(err, ErrWebhookRetentionConfig) {
			t.Fatalf("%s=%s error = %v, want ErrWebhookRetentionConfig", key, value, err)
		}
	}
}

func TestWebhookRetentionOptionsRejectUnsafeLimits(t *testing.T) {
	if _, err := CleanupWebhookDeliveries(t.Context(), nil, DefaultWebhookRetentionOptions()); err == nil {
		t.Fatal("cleanup accepted a nil pool")
	}
	if _, err := (WebhookRetentionOptions{BatchSize: MaxWebhookRetentionBatchSize + 1}).normalize(); !errors.Is(err, ErrWebhookRetentionConfig) {
		t.Fatalf("oversize batch error = %v, want ErrWebhookRetentionConfig", err)
	}
	if _, err := (WebhookRetentionOptions{MaxBatches: MaxWebhookRetentionMaxBatches + 1}).normalize(); !errors.Is(err, ErrWebhookRetentionConfig) {
		t.Fatalf("oversize max batches error = %v, want ErrWebhookRetentionConfig", err)
	}
}
