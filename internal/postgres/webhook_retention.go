package postgres

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

const (
	// WebhookSuccessRetention and WebhookFailedRetention are the approved
	// retention periods for terminal webhook delivery states.
	WebhookSuccessRetention = 90 * 24 * time.Hour
	WebhookFailedRetention  = 180 * 24 * time.Hour

	DefaultWebhookRetentionBatchSize  = 500
	MaxWebhookRetentionBatchSize      = 500
	DefaultWebhookRetentionMaxBatches = 100
	MaxWebhookRetentionMaxBatches     = 1000
	DefaultWebhookRetentionTimeout    = 5 * time.Minute

	minWebhookRetentionTimeout = time.Second
	maxWebhookRetentionTimeout = time.Hour
)

var ErrWebhookRetentionConfig = errors.New("webhook retention configuration is invalid")

type WebhookRetentionConfig struct {
	BatchSize  int
	MaxBatches int
	Timeout    time.Duration
}

type WebhookRetentionOptions struct {
	BatchSize        int
	MaxBatches       int
	SuccessRetention time.Duration
	FailedRetention  time.Duration
}

type WebhookRetentionResult struct {
	SucceededDeleted int64
	FailedDeleted    int64
	Batches          int
	Duration         time.Duration
	LimitReached     bool
}

func (r WebhookRetentionResult) TotalDeleted() int64 {
	return r.SucceededDeleted + r.FailedDeleted
}

func DefaultWebhookRetentionConfig() WebhookRetentionConfig {
	return WebhookRetentionConfig{
		BatchSize:  DefaultWebhookRetentionBatchSize,
		MaxBatches: DefaultWebhookRetentionMaxBatches,
		Timeout:    DefaultWebhookRetentionTimeout,
	}
}

func DefaultWebhookRetentionOptions() WebhookRetentionOptions {
	return WebhookRetentionOptions{
		BatchSize:        DefaultWebhookRetentionBatchSize,
		MaxBatches:       DefaultWebhookRetentionMaxBatches,
		SuccessRetention: WebhookSuccessRetention,
		FailedRetention:  WebhookFailedRetention,
	}
}

func LoadWebhookRetentionConfig(getenv func(string) string) (WebhookRetentionConfig, error) {
	config := DefaultWebhookRetentionConfig()
	var err error
	config.BatchSize, err = retentionIntegerSetting(getenv, "ATLAS_WEBHOOK_RETENTION_BATCH_SIZE", config.BatchSize, 1, MaxWebhookRetentionBatchSize)
	if err != nil {
		return WebhookRetentionConfig{}, err
	}
	config.MaxBatches, err = retentionIntegerSetting(getenv, "ATLAS_WEBHOOK_RETENTION_MAX_BATCHES", config.MaxBatches, 1, MaxWebhookRetentionMaxBatches)
	if err != nil {
		return WebhookRetentionConfig{}, err
	}
	config.Timeout, err = durationSetting(getenv, "ATLAS_WEBHOOK_RETENTION_TIMEOUT", config.Timeout, minWebhookRetentionTimeout, maxWebhookRetentionTimeout)
	if err != nil {
		return WebhookRetentionConfig{}, fmt.Errorf("%w: %v", ErrWebhookRetentionConfig, err)
	}
	return config, nil
}

func (c WebhookRetentionConfig) Validate() error {
	if c.BatchSize < 1 || c.BatchSize > MaxWebhookRetentionBatchSize {
		return retentionConfigError(fmt.Sprintf("ATLAS_WEBHOOK_RETENTION_BATCH_SIZE must be an integer between 1 and %d", MaxWebhookRetentionBatchSize))
	}
	if c.MaxBatches < 1 || c.MaxBatches > MaxWebhookRetentionMaxBatches {
		return retentionConfigError(fmt.Sprintf("ATLAS_WEBHOOK_RETENTION_MAX_BATCHES must be an integer between 1 and %d", MaxWebhookRetentionMaxBatches))
	}
	if c.Timeout < minWebhookRetentionTimeout || c.Timeout > maxWebhookRetentionTimeout {
		return retentionConfigError(fmt.Sprintf("ATLAS_WEBHOOK_RETENTION_TIMEOUT must be a duration between %s and %s", minWebhookRetentionTimeout, maxWebhookRetentionTimeout))
	}
	return nil
}

func IsWebhookRetentionConfigError(err error) bool {
	return errors.Is(err, ErrWebhookRetentionConfig)
}

func retentionConfigError(message string) error {
	return fmt.Errorf("%w: %s", ErrWebhookRetentionConfig, message)
}

func retentionIntegerSetting(getenv func(string) string, key string, fallback, minimum, maximum int) (int, error) {
	raw := strings.TrimSpace(getenv(key))
	if raw == "" {
		return fallback, nil
	}
	value, err := strconv.Atoi(raw)
	if err != nil || value < minimum || value > maximum {
		return 0, retentionConfigError(fmt.Sprintf("%s must be an integer between %d and %d", key, minimum, maximum))
	}
	return value, nil
}

func (o WebhookRetentionOptions) normalize() (WebhookRetentionOptions, error) {
	defaults := DefaultWebhookRetentionOptions()
	if o.BatchSize == 0 {
		o.BatchSize = defaults.BatchSize
	}
	if o.MaxBatches == 0 {
		o.MaxBatches = defaults.MaxBatches
	}
	if o.SuccessRetention == 0 {
		o.SuccessRetention = defaults.SuccessRetention
	}
	if o.FailedRetention == 0 {
		o.FailedRetention = defaults.FailedRetention
	}
	if o.BatchSize < 1 || o.BatchSize > MaxWebhookRetentionBatchSize {
		return WebhookRetentionOptions{}, fmt.Errorf("%w: batch size must be between 1 and %d", ErrWebhookRetentionConfig, MaxWebhookRetentionBatchSize)
	}
	if o.MaxBatches < 1 || o.MaxBatches > MaxWebhookRetentionMaxBatches {
		return WebhookRetentionOptions{}, fmt.Errorf("%w: max batches must be between 1 and %d", ErrWebhookRetentionConfig, MaxWebhookRetentionMaxBatches)
	}
	if o.SuccessRetention <= 0 || o.FailedRetention <= 0 {
		return WebhookRetentionOptions{}, fmt.Errorf("%w: retention periods must be positive", ErrWebhookRetentionConfig)
	}
	return o, nil
}

// CleanupWebhookDeliveries deletes terminal webhook deliveries older than the
// approved retention periods. Pending and delivering rows are never eligible,
// including delivering rows whose lease has expired.
func CleanupWebhookDeliveries(ctx context.Context, pool *pgxpool.Pool, options WebhookRetentionOptions) (result WebhookRetentionResult, err error) {
	if pool == nil {
		return result, errors.New("database pool is required")
	}
	options, err = options.normalize()
	if err != nil {
		return result, err
	}
	started := time.Now()
	defer func() { result.Duration = time.Since(started) }()

	for batch := 0; batch < options.MaxBatches; batch++ {
		if err := ctx.Err(); err != nil {
			return result, err
		}
		deleted, err := cleanupRetentionBatch(ctx, pool, options, batch%2 == 1)
		if err != nil {
			return result, err
		}
		result.SucceededDeleted += deleted.succeeded
		result.FailedDeleted += deleted.failed
		result.Batches++
		if deleted.total() < int64(options.BatchSize) {
			break
		}
		if batch+1 == options.MaxBatches {
			result.LimitReached = true
		}
	}
	return result, nil
}

type retentionBatchCounts struct {
	succeeded int64
	failed    int64
}

func (c retentionBatchCounts) total() int64 { return c.succeeded + c.failed }

func cleanupRetentionBatch(ctx context.Context, pool *pgxpool.Pool, options WebhookRetentionOptions, failedFirst bool) (counts retentionBatchCounts, err error) {
	tx, err := pool.Begin(ctx)
	if err != nil {
		return counts, fmt.Errorf("begin webhook retention batch: %w", err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()

	remaining := options.BatchSize
	deleteSucceeded := func() error {
		var deleteErr error
		counts.succeeded, deleteErr = deleteRetentionRows(ctx, tx, "succeeded", "delivered_at", options.SuccessRetention, remaining)
		if deleteErr != nil {
			return fmt.Errorf("delete expired successful webhook deliveries: %w", deleteErr)
		}
		remaining -= int(counts.succeeded)
		return nil
	}
	deleteFailed := func() error {
		var deleteErr error
		counts.failed, deleteErr = deleteRetentionRows(ctx, tx, "failed", "updated_at", options.FailedRetention, remaining)
		if deleteErr != nil {
			return fmt.Errorf("delete expired failed webhook deliveries: %w", deleteErr)
		}
		remaining -= int(counts.failed)
		return nil
	}
	if failedFirst {
		if err := deleteFailed(); err != nil {
			return counts, err
		}
		if remaining > 0 {
			if err := deleteSucceeded(); err != nil {
				return counts, err
			}
		}
	} else {
		if err := deleteSucceeded(); err != nil {
			return counts, err
		}
		if remaining > 0 {
			if err := deleteFailed(); err != nil {
				return counts, err
			}
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return counts, fmt.Errorf("commit webhook retention batch: %w", err)
	}
	return counts, nil
}

func deleteRetentionRows(ctx context.Context, tx pgx.Tx, status, timestampColumn string, retention time.Duration, limit int) (int64, error) {
	// The DELETE acquires the row lock and rechecks the predicate under READ
	// COMMITTED. This avoids requiring UPDATE just to take FOR UPDATE and makes
	// a concurrent replay either win the lock or leave the row ineligible.
	query := fmt.Sprintf(`WITH candidates AS (
		SELECT id FROM atlas_webhook_deliveries
		WHERE status = $1 AND %s < now() - ($2::bigint * interval '1 microsecond')
		ORDER BY %s, id
		LIMIT $3
	)
	DELETE FROM atlas_webhook_deliveries d
	USING candidates c
	WHERE d.id = c.id
	  AND d.status = $1
	  AND d.%s < now() - ($2::bigint * interval '1 microsecond')`, timestampColumn, timestampColumn, timestampColumn)
	tag, err := tx.Exec(ctx, query, status, retention.Microseconds(), limit)
	if err != nil {
		return 0, err
	}
	return tag.RowsAffected(), nil
}
