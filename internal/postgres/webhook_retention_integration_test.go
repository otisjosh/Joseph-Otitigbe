package postgres

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

func retentionCreateEndpoint(t *testing.T, ctx context.Context, pool *pgxpool.Pool, suffix string) int64 {
	t.Helper()
	var id int64
	if err := pool.QueryRow(ctx, `INSERT INTO atlas_webhook_endpoints (name, url, secret, event_types, active)
VALUES ($1, $2, $3, ARRAY['record.created'], true) RETURNING id`,
		"retention-"+suffix, "https://example.test/retention", "retention-secret").Scan(&id); err != nil {
		t.Fatalf("create retention endpoint: %v", err)
	}
	return id
}

func retentionInsertDelivery(t *testing.T, ctx context.Context, pool *pgxpool.Pool, endpointID int64, status string, age time.Duration) int64 {
	t.Helper()
	now := time.Now().UTC()
	var deliveredAt, claimedUntil any
	if status == "succeeded" {
		deliveredAt = now.Add(-age)
	}
	if status == "delivering" {
		claimedUntil = now.Add(-time.Hour)
	}
	var id int64
	if err := pool.QueryRow(ctx, `INSERT INTO atlas_webhook_deliveries
(endpoint_id, event_id, event_type, payload, status, attempts, next_attempt_at, created_at, updated_at, delivered_at, claim_token, claimed_until)
VALUES ($1, $2, 'record.created', '{}'::jsonb, $3, 1, $4, $5, $5, $6, gen_random_uuid(), $7)
RETURNING id`,
		endpointID, fmt.Sprintf("retention-%d-%s", time.Now().UnixNano(), status), status,
		now, now.Add(-age), deliveredAt, claimedUntil).Scan(&id); err != nil {
		t.Fatalf("insert retention delivery: %v", err)
	}
	return id
}

func retentionDeliveryIDs(t *testing.T, ctx context.Context, pool *pgxpool.Pool) map[int64]string {
	t.Helper()
	rows, err := pool.Query(ctx, `SELECT id, status FROM atlas_webhook_deliveries ORDER BY id`)
	if err != nil {
		t.Fatalf("list retention deliveries: %v", err)
	}
	defer rows.Close()
	deliveries := make(map[int64]string)
	for rows.Next() {
		var id int64
		var status string
		if err := rows.Scan(&id, &status); err != nil {
			t.Fatalf("scan retention delivery: %v", err)
		}
		deliveries[id] = status
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("list retention deliveries: %v", err)
	}
	return deliveries
}

func TestWebhookRetentionDeletesOnlyExpiredTerminalDeliveries(t *testing.T) {
	pool := isolatedPool(t)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	endpointID := retentionCreateEndpoint(t, ctx, pool, "policy")

	oldSuccess := retentionInsertDelivery(t, ctx, pool, endpointID, "succeeded", WebhookSuccessRetention+time.Hour)
	newSuccess := retentionInsertDelivery(t, ctx, pool, endpointID, "succeeded", WebhookSuccessRetention-time.Hour)
	oldFailed := retentionInsertDelivery(t, ctx, pool, endpointID, "failed", WebhookFailedRetention+time.Hour)
	newFailed := retentionInsertDelivery(t, ctx, pool, endpointID, "failed", WebhookFailedRetention-time.Hour)
	oldPending := retentionInsertDelivery(t, ctx, pool, endpointID, "pending", 3650*24*time.Hour)
	oldDelivering := retentionInsertDelivery(t, ctx, pool, endpointID, "delivering", 3650*24*time.Hour)

	result, err := CleanupWebhookDeliveries(ctx, pool, DefaultWebhookRetentionOptions())
	if err != nil {
		t.Fatalf("CleanupWebhookDeliveries() error = %v", err)
	}
	if result.SucceededDeleted != 1 || result.FailedDeleted != 1 || result.TotalDeleted() != 2 {
		t.Fatalf("retention result = %+v, want one successful and one failed deletion", result)
	}
	if result.Duration <= 0 || result.Batches < 1 {
		t.Fatalf("retention result duration/batches = %s/%d, want positive metrics", result.Duration, result.Batches)
	}
	remaining := retentionDeliveryIDs(t, ctx, pool)
	for _, id := range []int64{oldSuccess, oldFailed} {
		if _, ok := remaining[id]; ok {
			t.Fatalf("expired delivery %d remains after cleanup", id)
		}
	}
	for _, id := range []int64{newSuccess, newFailed, oldPending, oldDelivering} {
		if _, ok := remaining[id]; !ok {
			t.Fatalf("retained delivery %d was deleted", id)
		}
	}
	var endpointCount int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM atlas_webhook_endpoints`).Scan(&endpointCount); err != nil {
		t.Fatalf("count endpoints after retention: %v", err)
	}
	if endpointCount != 1 {
		t.Fatalf("endpoint count after retention = %d, want 1", endpointCount)
	}
}

func TestWebhookRetentionRespectsBatchLimitAndIsIdempotent(t *testing.T) {
	pool := isolatedPool(t)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	endpointID := retentionCreateEndpoint(t, ctx, pool, "batch")
	for i := 0; i < 7; i++ {
		retentionInsertDelivery(t, ctx, pool, endpointID, "succeeded", WebhookSuccessRetention+time.Hour)
	}

	options := WebhookRetentionOptions{BatchSize: 2, MaxBatches: 10}
	result, err := CleanupWebhookDeliveries(ctx, pool, options)
	if err != nil {
		t.Fatalf("first CleanupWebhookDeliveries() error = %v", err)
	}
	if result.SucceededDeleted != 7 || result.Batches != 4 || result.LimitReached {
		t.Fatalf("first cleanup result = %+v, want 7 rows in 4 batches without limit", result)
	}
	if len(retentionDeliveryIDs(t, ctx, pool)) != 0 {
		t.Fatal("eligible deliveries remain after first cleanup")
	}

	second, err := CleanupWebhookDeliveries(ctx, pool, options)
	if err != nil {
		t.Fatalf("second CleanupWebhookDeliveries() error = %v", err)
	}
	if second.TotalDeleted() != 0 || second.Batches != 1 {
		t.Fatalf("idempotent cleanup result = %+v, want no further deletions", second)
	}

	if _, err := CleanupWebhookDeliveries(ctx, pool, WebhookRetentionOptions{BatchSize: MaxWebhookRetentionBatchSize + 1}); err == nil {
		t.Fatal("cleanup accepted a batch size above the hard limit")
	}
}

func TestWebhookRetentionInterruptionAndRetryAreSafe(t *testing.T) {
	pool := isolatedPool(t)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	endpointID := retentionCreateEndpoint(t, ctx, pool, "retry")
	for i := 0; i < 3; i++ {
		retentionInsertDelivery(t, ctx, pool, endpointID, "succeeded", WebhookSuccessRetention+time.Hour)
	}

	canceledCtx, cancelRun := context.WithCancel(context.Background())
	cancelRun()
	if _, err := CleanupWebhookDeliveries(canceledCtx, pool, WebhookRetentionOptions{BatchSize: 2, MaxBatches: 10}); err == nil {
		t.Fatal("cleanup with a canceled context succeeded, want interruption error")
	}
	if len(retentionDeliveryIDs(t, ctx, pool)) != 3 {
		t.Fatal("canceled cleanup deleted rows, want an untouched set")
	}

	partial, err := CleanupWebhookDeliveries(ctx, pool, WebhookRetentionOptions{BatchSize: 2, MaxBatches: 1})
	if err != nil {
		t.Fatalf("partial cleanup error = %v", err)
	}
	if partial.TotalDeleted() != 2 || !partial.LimitReached {
		t.Fatalf("partial cleanup result = %+v, want 2 rows and a reached limit", partial)
	}
	retry, err := CleanupWebhookDeliveries(ctx, pool, WebhookRetentionOptions{BatchSize: 2, MaxBatches: 10})
	if err != nil {
		t.Fatalf("retry cleanup error = %v", err)
	}
	if retry.TotalDeleted() != 1 {
		t.Fatalf("retry deleted %d rows, want 1", retry.TotalDeleted())
	}
}

func TestWebhookRetentionConcurrentRunsAndDeliveryStateAreSafe(t *testing.T) {
	pool := isolatedPool(t)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	endpointID := retentionCreateEndpoint(t, ctx, pool, "concurrent")
	for i := 0; i < 7; i++ {
		retentionInsertDelivery(t, ctx, pool, endpointID, "succeeded", WebhookSuccessRetention+time.Hour)
	}
	pending := retentionInsertDelivery(t, ctx, pool, endpointID, "pending", 3650*24*time.Hour)
	delivering := retentionInsertDelivery(t, ctx, pool, endpointID, "delivering", 3650*24*time.Hour)

	type outcome struct {
		result WebhookRetentionResult
		err    error
	}
	outcomes := make(chan outcome, 2)
	var started sync.WaitGroup
	started.Add(2)
	for i := 0; i < 2; i++ {
		go func() {
			started.Done()
			result, err := CleanupWebhookDeliveries(ctx, pool, WebhookRetentionOptions{BatchSize: 1, MaxBatches: 100})
			outcomes <- outcome{result: result, err: err}
		}()
	}
	started.Wait()
	var total int64
	for i := 0; i < 2; i++ {
		outcome := <-outcomes
		if outcome.err != nil {
			t.Fatalf("concurrent cleanup error = %v", outcome.err)
		}
		total += outcome.result.TotalDeleted()
	}
	if total != 7 {
		t.Fatalf("concurrent cleanup deleted %d rows, want 7", total)
	}
	remaining := retentionDeliveryIDs(t, ctx, pool)
	if status, ok := remaining[pending]; !ok || status != "pending" {
		t.Fatalf("pending delivery state = %q, present=%t, want pending", status, ok)
	}
	if status, ok := remaining[delivering]; !ok || status != "delivering" {
		t.Fatalf("delivering delivery state = %q, present=%t, want delivering", status, ok)
	}
}

func TestWebhookRetentionIndexesSupportCandidateQueries(t *testing.T) {
	pool := isolatedPool(t)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin retention plan transaction: %v", err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	if _, err := tx.Exec(ctx, `SET LOCAL enable_seqscan = off`); err != nil {
		t.Fatalf("disable sequential scan for plan check: %v", err)
	}
	for _, tc := range []struct {
		name      string
		query     string
		indexName string
	}{
		{
			name:      "succeeded",
			query:     `EXPLAIN SELECT id FROM atlas_webhook_deliveries WHERE status = 'succeeded' AND delivered_at < now() - interval '90 days' ORDER BY delivered_at, id LIMIT 500`,
			indexName: "atlas_webhook_deliveries_retention_succeeded_idx",
		},
		{
			name:      "failed",
			query:     `EXPLAIN SELECT id FROM atlas_webhook_deliveries WHERE status = 'failed' AND updated_at < now() - interval '180 days' ORDER BY updated_at, id LIMIT 500`,
			indexName: "atlas_webhook_deliveries_retention_failed_idx",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rows, err := tx.Query(ctx, tc.query)
			if err != nil {
				t.Fatalf("EXPLAIN retention query: %v", err)
			}
			var plan []string
			for rows.Next() {
				var line string
				if err := rows.Scan(&line); err != nil {
					rows.Close()
					t.Fatalf("scan retention plan: %v", err)
				}
				plan = append(plan, line)
			}
			if err := rows.Err(); err != nil {
				rows.Close()
				t.Fatalf("read retention plan: %v", err)
			}
			rows.Close()
			if !strings.Contains(strings.Join(plan, "\n"), tc.indexName) {
				t.Fatalf("retention plan did not use %s: %s", tc.indexName, strings.Join(plan, "\n"))
			}
		})
	}
}

func TestWebhookRetentionDoesNotDeleteReplayedDelivery(t *testing.T) {
	pool := isolatedPool(t)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	endpointID := retentionCreateEndpoint(t, ctx, pool, "replay")
	deliveryID := retentionInsertDelivery(t, ctx, pool, endpointID, "failed", WebhookFailedRetention+time.Hour)
	store := NewWebhookStore(pool)
	if _, err := store.ReplayDelivery(ctx, endpointID, deliveryID); err != nil {
		t.Fatalf("ReplayDelivery() error = %v", err)
	}
	result, err := CleanupWebhookDeliveries(ctx, pool, DefaultWebhookRetentionOptions())
	if err != nil {
		t.Fatalf("CleanupWebhookDeliveries() error = %v", err)
	}
	if result.TotalDeleted() != 0 {
		t.Fatalf("cleanup deleted a replayed delivery: %+v", result)
	}
	remaining := retentionDeliveryIDs(t, ctx, pool)
	if status, ok := remaining[deliveryID]; !ok || status != "pending" {
		t.Fatalf("replayed delivery status = %q, present=%t, want pending", status, ok)
	}
}

func TestWebhookRetentionWaitsForReplayAndRetainsDelivery(t *testing.T) {
	pool := isolatedPool(t)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	endpointID := retentionCreateEndpoint(t, ctx, pool, "replay-race")
	deliveryID := retentionInsertDelivery(t, ctx, pool, endpointID, "failed", WebhookFailedRetention+time.Hour)

	hold, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin replay lock transaction: %v", err)
	}
	defer func() { _ = hold.Rollback(context.Background()) }()
	var lockedID int64
	if err := hold.QueryRow(ctx, `SELECT id FROM atlas_webhook_deliveries WHERE id = $1 FOR UPDATE`, deliveryID).Scan(&lockedID); err != nil {
		t.Fatalf("lock replay delivery: %v", err)
	}

	type outcome struct {
		result WebhookRetentionResult
		err    error
	}
	done := make(chan outcome, 1)
	go func() {
		result, err := CleanupWebhookDeliveries(ctx, pool, DefaultWebhookRetentionOptions())
		done <- outcome{result: result, err: err}
	}()
	time.Sleep(100 * time.Millisecond)
	if _, err := hold.Exec(ctx, `UPDATE atlas_webhook_deliveries SET status = 'pending', delivered_at = NULL, updated_at = now() WHERE id = $1`, deliveryID); err != nil {
		t.Fatalf("simulate concurrent replay: %v", err)
	}
	if err := hold.Commit(ctx); err != nil {
		t.Fatalf("commit concurrent replay: %v", err)
	}
	completed := <-done
	if completed.err != nil {
		t.Fatalf("cleanup during replay error = %v", completed.err)
	}
	if completed.result.TotalDeleted() != 0 {
		t.Fatalf("cleanup deleted a concurrently replayed delivery: %+v", completed.result)
	}
	remaining := retentionDeliveryIDs(t, ctx, pool)
	if status, ok := remaining[deliveryID]; !ok || status != "pending" {
		t.Fatalf("concurrently replayed delivery status = %q, present=%t, want pending", status, ok)
	}
}
