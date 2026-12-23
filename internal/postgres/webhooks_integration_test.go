package postgres

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"runtime"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/otisjosh/Joseph-Otitigbe/internal/webhooks"
)

func TestWebhookStoreEnqueuesClaimsCompletesAndFailsDeliveries(t *testing.T) {
	pool := isolatedPool(t)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	store := NewWebhookStore(pool)
	recordStore := NewStore(pool)

	endpoint, err := store.CreateEndpoint(ctx, webhooks.Endpoint{
		Name:       "Billing",
		URL:        "https://example.test/hooks/billing",
		EventTypes: []string{webhooks.EventRecordCreated},
		Active:     true,
	}, "test-secret")
	if err != nil {
		t.Fatalf("CreateEndpoint() error = %v", err)
	}
	if endpoint.ID < 1 || !endpoint.Active {
		t.Fatalf("endpoint = %+v, want an active endpoint", endpoint)
	}

	record, err := recordStore.Create(ctx, "Ada Lovelace", fmt.Sprintf("ada-%d@example.test", time.Now().UnixNano()))
	if err != nil {
		t.Fatalf("Create record error = %v", err)
	}
	deliveries, err := store.ListDeliveries(ctx, endpoint.ID, 10)
	if err != nil {
		t.Fatalf("ListDeliveries() error = %v", err)
	}
	if len(deliveries) != 1 || deliveries[0].Status != "pending" || deliveries[0].EventType != webhooks.EventRecordCreated || deliveries[0].EventID == "" {
		t.Fatalf("deliveries = %+v, want one pending record.created delivery", deliveries)
	}
	if pending, delivering, err := store.CountDeliveryStatuses(ctx); err != nil || pending != 1 || delivering != 0 {
		t.Fatalf("CountDeliveryStatuses() = %d/%d, err=%v; want one pending delivery", pending, delivering, err)
	}

	jobs, err := store.ClaimDeliveries(ctx, 10, time.Minute)
	if err != nil {
		t.Fatalf("ClaimDeliveries() error = %v", err)
	}
	if len(jobs) != 1 {
		t.Fatalf("claimed jobs = %+v, want one", jobs)
	}
	if pending, delivering, err := store.CountDeliveryStatuses(ctx); err != nil || pending != 0 || delivering != 1 {
		t.Fatalf("CountDeliveryStatuses() after claim = %d/%d, err=%v; want one delivering delivery", pending, delivering, err)
	}
	job := jobs[0]
	if job.URL != endpoint.URL || job.Secret != "test-secret" || job.Attempts != 1 || job.Status != "delivering" {
		t.Fatalf("job = %+v, want endpoint details and first attempt", job)
	}
	var event struct {
		Type string `json:"type"`
		Data struct {
			ID int64 `json:"id"`
		} `json:"data"`
	}
	if err := json.Unmarshal(job.Payload, &event); err != nil {
		t.Fatalf("decode payload: %v", err)
	}
	if event.Type != webhooks.EventRecordCreated || event.Data.ID != record.ID {
		t.Fatalf("payload = %+v, want record %d", event, record.ID)
	}
	if err := store.CompleteDelivery(ctx, job.ID, job.ClaimToken); err != nil {
		t.Fatalf("CompleteDelivery() error = %v", err)
	}
	deliveries, err = store.ListDeliveries(ctx, endpoint.ID, 10)
	if err != nil {
		t.Fatalf("ListDeliveries() after completion error = %v", err)
	}
	if len(deliveries) != 1 || deliveries[0].Status != "succeeded" || deliveries[0].DeliveredAt == nil {
		t.Fatalf("deliveries after completion = %+v, want one succeeded delivery", deliveries)
	}
	if pending, delivering, err := store.CountDeliveryStatuses(ctx); err != nil || pending != 0 || delivering != 0 {
		t.Fatalf("CountDeliveryStatuses() after completion = %d/%d, err=%v; want no queued deliveries", pending, delivering, err)
	}

	if _, err := recordStore.Create(ctx, "Grace Hopper", fmt.Sprintf("grace-%d@example.test", time.Now().UnixNano())); err != nil {
		t.Fatalf("Create second record error = %v", err)
	}
	jobs, err = store.ClaimDeliveries(ctx, 10, time.Minute)
	if err != nil || len(jobs) != 1 {
		t.Fatalf("second ClaimDeliveries() = %+v, error = %v, want one", jobs, err)
	}
	next := time.Now().UTC().Add(time.Minute)
	if err := store.FailDelivery(ctx, jobs[0].ID, jobs[0].ClaimToken, next, "temporary failure", false); err != nil {
		t.Fatalf("FailDelivery(retry) error = %v", err)
	}
	deliveries, err = store.ListDeliveries(ctx, endpoint.ID, 10)
	if err != nil {
		t.Fatalf("ListDeliveries() after retry error = %v", err)
	}
	if deliveries[0].Status != "pending" || deliveries[0].Attempts != 1 || deliveries[0].LastError == nil || *deliveries[0].LastError != "temporary failure" {
		t.Fatalf("delivery after retry = %+v, want pending with a retry error", deliveries[0])
	}

	if _, err := recordStore.Create(ctx, "Katherine Johnson", fmt.Sprintf("katherine-%d@example.test", time.Now().UnixNano())); err != nil {
		t.Fatalf("Create third record error = %v", err)
	}
	jobs, err = store.ClaimDeliveries(ctx, 10, time.Minute)
	if err != nil || len(jobs) != 1 {
		t.Fatalf("third ClaimDeliveries() = %+v, error = %v, want one", jobs, err)
	}
	if err := store.FailDelivery(ctx, jobs[0].ID, jobs[0].ClaimToken, time.Now().UTC(), "permanent failure", true); err != nil {
		t.Fatalf("FailDelivery(final) error = %v", err)
	}
	deliveries, err = store.ListDeliveries(ctx, endpoint.ID, 10)
	if err != nil {
		t.Fatalf("ListDeliveries() after final failure error = %v", err)
	}
	if deliveries[0].Status != "failed" || deliveries[0].LastError == nil || *deliveries[0].LastError != "permanent failure" {
		t.Fatalf("delivery after final failure = %+v, want failed", deliveries[0])
	}
}

func TestWebhookStoreDeactivationDisablesPendingDeliveries(t *testing.T) {
	pool := isolatedPool(t)
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	store := NewWebhookStore(pool)
	recordStore := NewStore(pool)

	endpoint, err := store.CreateEndpoint(ctx, webhooks.Endpoint{
		Name:       "Disabled",
		URL:        "https://example.test/hooks/disabled",
		EventTypes: []string{webhooks.EventRecordCreated},
		Active:     true,
	}, "test-secret")
	if err != nil {
		t.Fatalf("CreateEndpoint() error = %v", err)
	}
	if _, err := recordStore.Create(ctx, "Pending", fmt.Sprintf("pending-%d@example.test", time.Now().UnixNano())); err != nil {
		t.Fatalf("Create record error = %v", err)
	}
	disabled, err := store.DeleteEndpoint(ctx, endpoint.ID, nil)
	if err != nil {
		t.Fatalf("DeleteEndpoint() error = %v", err)
	}
	if disabled.Active {
		t.Fatalf("deleted endpoint = %+v, want inactive", disabled)
	}
	deliveries, err := store.ListDeliveries(ctx, endpoint.ID, 10)
	if err != nil {
		t.Fatalf("ListDeliveries() error = %v", err)
	}
	if len(deliveries) != 1 || deliveries[0].Status != "failed" || deliveries[0].LastError == nil || *deliveries[0].LastError != "endpoint disabled" {
		t.Fatalf("deliveries = %+v, want one failed delivery", deliveries)
	}
	jobs, err := store.ClaimDeliveries(ctx, 10, time.Minute)
	if err != nil || len(jobs) != 0 {
		t.Fatalf("ClaimDeliveries() = %+v, error = %v, want none", jobs, err)
	}
	if _, err := store.DeleteEndpoint(ctx, endpoint.ID, nil); !errors.Is(err, webhooks.ErrNotFound) {
		t.Fatalf("second DeleteEndpoint() error = %v, want ErrNotFound", err)
	}
}

func TestWebhookStorePersistsMetadataAndAuditEvents(t *testing.T) {
	pool := isolatedPool(t)
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	store := NewWebhookStore(pool)

	endpoint, err := store.CreateEndpoint(ctx, webhooks.Endpoint{
		Name:       "Audit",
		URL:        "https://example.test/hooks/audit",
		EventTypes: []string{webhooks.EventRecordCreated},
		Active:     true,
	}, "test-secret")
	if err != nil {
		t.Fatalf("CreateEndpoint() error = %v", err)
	}
	endpoints, err := store.ListEndpoints(ctx)
	if err != nil {
		t.Fatalf("ListEndpoints() error = %v", err)
	}
	if len(endpoints) != 1 || endpoints[0].ID != endpoint.ID || endpoints[0].Name != "Audit" {
		t.Fatalf("endpoints = %+v, want the created endpoint", endpoints)
	}
	loaded, err := store.GetEndpoint(ctx, endpoint.ID)
	if err != nil || loaded.ID != endpoint.ID {
		t.Fatalf("GetEndpoint() = %+v, error = %v", loaded, err)
	}
	if _, err := store.GetEndpoint(ctx, endpoint.ID+100); !errors.Is(err, webhooks.ErrNotFound) {
		t.Fatalf("GetEndpoint(missing) error = %v, want ErrNotFound", err)
	}
	if _, err := store.ListDeliveries(ctx, endpoint.ID+100, 10); !errors.Is(err, webhooks.ErrNotFound) {
		t.Fatalf("ListDeliveries(missing) error = %v, want ErrNotFound", err)
	}

	var auditCount int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM atlas_audit_events WHERE resource_type = 'webhook_endpoint' AND action = 'webhook_endpoint.created'`).Scan(&auditCount); err != nil {
		t.Fatalf("count webhook audit events: %v", err)
	}
	if auditCount != 1 {
		t.Fatalf("webhook audit event count = %d, want 1", auditCount)
	}
}

func TestWebhookWorkerDeliversRecordCreatedEndToEnd(t *testing.T) {
	pool := isolatedPool(t)
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	store := NewWebhookStore(pool)
	recordStore := NewStore(pool)

	received := make(chan struct{}, 1)
	var signature, timestamp string
	var body []byte
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		signature = r.Header.Get(webhooks.HeaderSignature)
		timestamp = r.Header.Get(webhooks.HeaderTimestamp)
		body, _ = io.ReadAll(r.Body)
		received <- struct{}{}
		w.WriteHeader(http.StatusNoContent)
	}))
	defer server.Close()

	endpoint, err := store.CreateEndpoint(ctx, webhooks.Endpoint{
		Name:       "End to end",
		URL:        server.URL,
		EventTypes: []string{webhooks.EventRecordCreated},
		Active:     true,
	}, "e2e-secret")
	if err != nil {
		t.Fatalf("CreateEndpoint() error = %v", err)
	}
	record, err := recordStore.Create(ctx, "End To End", fmt.Sprintf("e2e-%d@example.test", time.Now().UnixNano()))
	if err != nil {
		t.Fatalf("Create record error = %v", err)
	}

	worker := webhooks.NewWorker(store, slog.New(slog.NewTextHandler(io.Discard, nil)), server.Client())
	workerCtx, stopWorker := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		worker.Run(workerCtx)
	}()
	defer func() {
		stopWorker()
		<-done
	}()

	select {
	case <-received:
	case <-ctx.Done():
		t.Fatal("timed out waiting for webhook delivery")
	}

	deadline := time.Now().Add(5 * time.Second)
	for {
		deliveries, err := store.ListDeliveries(ctx, endpoint.ID, 10)
		if err == nil && len(deliveries) == 1 && deliveries[0].Status == "succeeded" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("delivery did not succeed: deliveries=%+v error=%v", deliveries, err)
		}
		time.Sleep(20 * time.Millisecond)
	}

	unixTimestamp, err := strconv.ParseInt(timestamp, 10, 64)
	if err != nil {
		t.Fatalf("timestamp header = %q, want Unix seconds", timestamp)
	}
	if signature != webhooks.Sign("e2e-secret", time.Unix(unixTimestamp, 0).UTC(), body) {
		t.Fatalf("signature header = %q, want a valid HMAC", signature)
	}
	var event struct {
		Type string `json:"type"`
		Data struct {
			ID int64 `json:"id"`
		} `json:"data"`
	}
	if err := json.Unmarshal(body, &event); err != nil {
		t.Fatalf("decode delivered body: %v", err)
	}
	if event.Type != webhooks.EventRecordCreated || event.Data.ID != record.ID {
		t.Fatalf("delivered event = %+v, want record %d", event, record.ID)
	}
}

func TestWebhookWorkerShutdownGracefullyCompletesInFlightDeliveryEndToEnd(t *testing.T) {
	pool := isolatedPool(t)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	store := NewWebhookStore(pool)
	recordStore := NewStore(pool)

	started := make(chan struct{})
	release := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		close(started)
		<-release
		w.WriteHeader(http.StatusNoContent)
	}))
	defer server.Close()

	endpoint, err := store.CreateEndpoint(ctx, webhooks.Endpoint{
		Name:       "Graceful shutdown",
		URL:        server.URL,
		EventTypes: []string{webhooks.EventRecordCreated},
		Active:     true,
	}, "shutdown-secret")
	if err != nil {
		t.Fatalf("CreateEndpoint() error = %v", err)
	}
	if _, err := recordStore.Create(ctx, "Graceful", fmt.Sprintf("graceful-%d@example.test", time.Now().UnixNano())); err != nil {
		t.Fatalf("Create record error = %v", err)
	}
	worker, err := webhooks.NewWorkerWithConfig(store, slog.New(slog.NewTextHandler(io.Discard, nil)), server.Client(), webhooks.WorkerConfig{
		PollInterval:    100 * time.Millisecond,
		ShutdownTimeout: 5 * time.Second,
		LeaseDuration:   time.Minute,
	})
	if err != nil {
		t.Fatalf("NewWorkerWithConfig() error = %v", err)
	}
	workerCtx, stopWorker := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		worker.Run(workerCtx)
	}()
	defer func() {
		stopWorker()
		select {
		case <-done:
		case <-time.After(6 * time.Second):
			t.Error("worker did not stop")
		}
	}()

	select {
	case <-started:
	case <-ctx.Done():
		t.Fatal("timed out waiting for in-flight delivery")
	}
	stopWorker()
	select {
	case <-done:
		t.Fatal("worker returned before the in-flight delivery finished")
	case <-time.After(100 * time.Millisecond):
	}
	close(release)
	select {
	case <-done:
	case <-ctx.Done():
		t.Fatal("timed out waiting for graceful worker shutdown")
	}
	deliveries, err := store.ListDeliveries(ctx, endpoint.ID, 10)
	if err != nil || len(deliveries) != 1 || deliveries[0].Status != "succeeded" {
		t.Fatalf("delivery after graceful shutdown = %+v, error = %v", deliveries, err)
	}
}

func TestWebhookWorkerTimeoutLeavesRecoverableClaimEndToEnd(t *testing.T) {
	pool := isolatedPool(t)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	store := NewWebhookStore(pool)
	recordStore := NewStore(pool)

	started := make(chan struct{})
	release := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, _ *http.Request) {
		close(started)
		<-release
	}))
	defer server.Close()

	endpoint, err := store.CreateEndpoint(ctx, webhooks.Endpoint{
		Name:       "Timeout recovery",
		URL:        server.URL,
		EventTypes: []string{webhooks.EventRecordCreated},
		Active:     true,
	}, "timeout-secret")
	if err != nil {
		t.Fatalf("CreateEndpoint() error = %v", err)
	}
	if _, err := recordStore.Create(ctx, "Timeout", fmt.Sprintf("timeout-%d@example.test", time.Now().UnixNano())); err != nil {
		t.Fatalf("Create record error = %v", err)
	}
	worker, err := webhooks.NewWorkerWithConfig(store, slog.New(slog.NewTextHandler(io.Discard, nil)), server.Client(), webhooks.WorkerConfig{
		PollInterval:    100 * time.Millisecond,
		ShutdownTimeout: time.Second,
		LeaseDuration:   time.Minute,
	})
	if err != nil {
		t.Fatalf("NewWorkerWithConfig() error = %v", err)
	}
	workerCtx, stopWorker := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		worker.Run(workerCtx)
	}()
	select {
	case <-started:
	case <-ctx.Done():
		t.Fatal("timed out waiting for in-flight delivery")
	}
	stopWorker()
	select {
	case <-done:
	case <-ctx.Done():
		t.Fatal("timed out waiting for worker shutdown timeout")
	}
	close(release)

	deliveries, err := store.ListDeliveries(ctx, endpoint.ID, 10)
	if err != nil || len(deliveries) != 1 || deliveries[0].Status != "delivering" {
		t.Fatalf("delivery after shutdown timeout = %+v, error = %v, want delivering", deliveries, err)
	}
	if _, err := pool.Exec(ctx, `UPDATE atlas_webhook_deliveries SET claimed_until = now() - interval '1 second' WHERE id = $1`, deliveries[0].ID); err != nil {
		t.Fatalf("expire claim: %v", err)
	}
	recovered, err := store.ClaimDeliveries(ctx, 10, time.Minute)
	if err != nil || len(recovered) != 1 || recovered[0].ID != deliveries[0].ID || recovered[0].Attempts != 2 {
		t.Fatalf("recovered ClaimDeliveries() = %+v, error = %v, want attempt 2", recovered, err)
	}
	if err := store.CompleteDelivery(ctx, recovered[0].ID, recovered[0].ClaimToken); err != nil {
		t.Fatalf("CompleteDelivery(recovered) error = %v", err)
	}
}

func TestWebhookStoreCountDeliveryStatusesWithLargeHistoricalDataset(t *testing.T) {
	pool := isolatedPool(t)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	store := NewWebhookStore(pool)
	endpoint, err := store.CreateEndpoint(ctx, webhooks.Endpoint{
		Name:       "Large history",
		URL:        "https://example.test/large-history",
		EventTypes: []string{webhooks.EventRecordCreated},
		Active:     true,
	}, "test-secret")
	if err != nil {
		t.Fatalf("CreateEndpoint() error = %v", err)
	}

	const (
		succeeded  = 50000
		failed     = 25000
		pending    = 11
		delivering = 7
	)
	inserts := []struct {
		query  string
		status string
		count  int
	}{
		{
			query: `INSERT INTO atlas_webhook_deliveries
				(endpoint_id, event_id, event_type, payload, status, attempts, next_attempt_at, last_error, created_at, updated_at, delivered_at)
				SELECT $1, 'large-succeeded-' || g, 'record.created', '{}'::jsonb, 'succeeded', 1,
					now() - interval '10 days', NULL, now() - interval '10 days', now() - interval '10 days', now() - interval '10 days'
				FROM generate_series(1, $2) AS g`,
			status: "succeeded",
			count:  succeeded,
		},
		{
			query: `INSERT INTO atlas_webhook_deliveries
				(endpoint_id, event_id, event_type, payload, status, attempts, next_attempt_at, last_error, created_at, updated_at, delivered_at)
				SELECT $1, 'large-failed-' || g, 'record.created', '{}'::jsonb, 'failed', 5,
					now() - interval '20 days', 'permanent failure', now() - interval '20 days', now() - interval '20 days', NULL
				FROM generate_series(1, $2) AS g`,
			status: "failed",
			count:  failed,
		},
		{
			query: `INSERT INTO atlas_webhook_deliveries
				(endpoint_id, event_id, event_type, payload, status, attempts, next_attempt_at, last_error, created_at, updated_at, delivered_at)
				SELECT $1, 'large-pending-' || g, 'record.created', '{}'::jsonb, 'pending', 0,
					now(), NULL, now(), now(), NULL
				FROM generate_series(1, $2) AS g`,
			status: "pending",
			count:  pending,
		},
		{
			query: `INSERT INTO atlas_webhook_deliveries
				(endpoint_id, event_id, event_type, payload, status, attempts, next_attempt_at, last_error, created_at, updated_at, delivered_at, claimed_until)
				SELECT $1, 'large-delivering-' || g, 'record.created', '{}'::jsonb, 'delivering', 1,
					now(), NULL, now(), now(), NULL, now() + interval '5 minutes'
				FROM generate_series(1, $2) AS g`,
			status: "delivering",
			count:  delivering,
		},
	}
	for _, insert := range inserts {
		if _, err := pool.Exec(ctx, insert.query, endpoint.ID, insert.count); err != nil {
			t.Fatalf("insert %s deliveries: %v", insert.status, err)
		}
	}

	gotPending, gotDelivering, err := store.CountDeliveryStatuses(ctx)
	if err != nil {
		t.Fatalf("CountDeliveryStatuses() error = %v", err)
	}
	if gotPending != pending || gotDelivering != delivering {
		t.Fatalf("CountDeliveryStatuses() = %d/%d, want %d/%d", gotPending, gotDelivering, pending, delivering)
	}
}

func TestWebhookStoreCountDeliveryStatusesConcurrentClaims(t *testing.T) {
	pool := isolatedPool(t)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	store := NewWebhookStore(pool)
	endpoint, err := store.CreateEndpoint(ctx, webhooks.Endpoint{
		Name:       "Concurrent claims",
		URL:        "https://example.test/concurrent-claims",
		EventTypes: []string{webhooks.EventRecordCreated},
		Active:     true,
	}, "test-secret")
	if err != nil {
		t.Fatalf("CreateEndpoint() error = %v", err)
	}

	const total = 100
	if _, err := pool.Exec(ctx, `INSERT INTO atlas_webhook_deliveries
		(endpoint_id, event_id, event_type, payload, status, attempts, next_attempt_at, last_error, created_at, updated_at, delivered_at)
		SELECT $1, 'concurrent-' || g, 'record.created', '{}'::jsonb, 'pending', 0,
			now(), NULL, now(), now(), NULL
		FROM generate_series(1, $2) AS g`, endpoint.ID, total); err != nil {
		t.Fatalf("insert pending deliveries: %v", err)
	}

	const workers = 4
	start := make(chan struct{})
	done := make(chan struct{})
	errCh := make(chan error, workers)
	var workerGroup sync.WaitGroup
	for i := 0; i < workers; i++ {
		workerGroup.Add(1)
		go func() {
			defer workerGroup.Done()
			<-start
			for {
				jobs, err := store.ClaimDeliveries(ctx, 5, time.Minute)
				if err != nil {
					errCh <- fmt.Errorf("claim deliveries: %w", err)
					return
				}
				if len(jobs) == 0 {
					return
				}
			}
		}()
	}
	go func() {
		workerGroup.Wait()
		close(done)
	}()
	close(start)

	for {
		select {
		case <-done:
			pending, delivering, err := store.CountDeliveryStatuses(ctx)
			if err != nil {
				t.Fatalf("CountDeliveryStatuses() after claims error = %v", err)
			}
			if pending != 0 || delivering != total {
				t.Fatalf("final CountDeliveryStatuses() = %d/%d, want 0/%d", pending, delivering, total)
			}
			select {
			case err := <-errCh:
				t.Fatal(err)
			default:
				return
			}
		default:
		}
		pending, delivering, err := store.CountDeliveryStatuses(ctx)
		if err != nil {
			t.Fatalf("CountDeliveryStatuses() during claims error = %v", err)
		}
		if pending+delivering != total {
			t.Fatalf("CountDeliveryStatuses() during claims = %d/%d, want active total %d", pending, delivering, total)
		}
		runtime.Gosched()
	}
}

func TestWebhookStoreCountDeliveryStatusesCanceledContext(t *testing.T) {
	pool := isolatedPool(t)
	store := NewWebhookStore(pool)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, _, err := store.CountDeliveryStatuses(ctx); err == nil {
		t.Fatal("CountDeliveryStatuses() succeeded with a canceled context")
	}
}

func TestWebhookStoreCountDeliveryStatusesExpiredContext(t *testing.T) {
	pool := isolatedPool(t)
	store := NewWebhookStore(pool)
	ctx, cancel := context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
	defer cancel()
	if _, _, err := store.CountDeliveryStatuses(ctx); err == nil {
		t.Fatal("CountDeliveryStatuses() succeeded with an expired context")
	}
}
