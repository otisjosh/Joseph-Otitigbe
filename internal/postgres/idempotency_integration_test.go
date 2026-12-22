package postgres

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/otisjosh/Joseph-Otitigbe/internal/auth"
	"github.com/otisjosh/Joseph-Otitigbe/internal/records"
	"github.com/otisjosh/Joseph-Otitigbe/internal/webhooks"
)

func idempotencyActor(t *testing.T, ctx context.Context, pool *pgxpool.Pool) (int64, context.Context) {
	t.Helper()
	manager := auth.NewKeyManager(NewKeyStore(pool))
	admin, _, err := manager.Create(ctx, fmt.Sprintf("idem-admin-%d", testEmailCounter.Add(1)), auth.RoleAdmin, nil)
	if err != nil {
		t.Fatalf("create idempotency admin: %v", err)
	}
	writer, _, err := manager.Create(ctx, fmt.Sprintf("idem-writer-%d", testEmailCounter.Add(1)), auth.RoleWriter, &admin.ID)
	if err != nil {
		t.Fatalf("create idempotency writer: %v", err)
	}
	return writer.ID, auth.ContextWithPrincipal(ctx, auth.Principal{KeyID: writer.ID, Role: auth.RoleWriter})
}

func idempotencyEndpoint(t *testing.T, ctx context.Context, store *WebhookStore) webhooks.Endpoint {
	t.Helper()
	endpoint, err := store.CreateEndpoint(ctx, webhooks.Endpoint{
		Name:       fmt.Sprintf("idempotency-%d", testEmailCounter.Add(1)),
		URL:        "https://example.test/hooks/idempotency",
		EventTypes: []string{webhooks.EventRecordCreated},
		Active:     true,
	}, "idempotency-secret")
	if err != nil {
		t.Fatalf("create idempotency webhook endpoint: %v", err)
	}
	return endpoint
}

func TestIdempotentSingleRecordReplayDoesNotDuplicate(t *testing.T) {
	pool := isolatedPool(t)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	actorID, ctx := idempotencyActor(t, ctx, pool)
	store := NewStore(pool)
	endpoint := idempotencyEndpoint(t, ctx, NewWebhookStore(pool))

	email := fmt.Sprintf("idem-single-%d@example.test", testEmailCounter.Add(1))
	scope := records.IdempotencyKey{
		ActorKeyID: actorID,
		Operation:  records.OperationRecordCreate,
		Key:        fmt.Sprintf("single-%d", testEmailCounter.Add(1)),
	}
	first, err := store.CreateWithIdempotency(ctx, "Ada Lovelace", email, scope)
	if err != nil {
		t.Fatalf("first idempotent create: %v", err)
	}
	if first.Status != http.StatusCreated || first.Replayed {
		t.Fatalf("first result = %+v, want new 201", first)
	}
	var firstRecord records.Record
	if err := json.Unmarshal(first.Body, &firstRecord); err != nil {
		t.Fatalf("decode first response: %v", err)
	}

	replay, err := store.CreateWithIdempotency(ctx, "Ada Lovelace", email, scope)
	if err != nil {
		t.Fatalf("replayed create: %v", err)
	}
	if !replay.Replayed || !bytes.Equal(replay.Body, first.Body) {
		t.Fatalf("replay = %+v, want original body %s", replay, first.Body)
	}

	var recordCount, auditCount int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM atlas_records WHERE lower(btrim(email)) = lower($1)`, email).Scan(&recordCount); err != nil {
		t.Fatalf("count records: %v", err)
	}
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM atlas_audit_events WHERE action = 'record.created' AND resource_id = $1`, firstRecord.ID).Scan(&auditCount); err != nil {
		t.Fatalf("count audit events: %v", err)
	}
	deliveries, err := NewWebhookStore(pool).ListDeliveries(ctx, endpoint.ID, 10)
	if err != nil {
		t.Fatalf("list deliveries: %v", err)
	}
	if recordCount != 1 || auditCount != 1 || len(deliveries) != 1 {
		t.Fatalf("replay side effects = records:%d audits:%d deliveries:%d, want 1/1/1", recordCount, auditCount, len(deliveries))
	}

	if _, err := store.CreateWithIdempotency(ctx, "Grace Hopper", fmt.Sprintf("idem-other-%d@example.test", testEmailCounter.Add(1)), scope); !errors.Is(err, records.ErrIdempotencyConflict) {
		t.Fatalf("different payload error = %v, want ErrIdempotencyConflict", err)
	}
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM atlas_records WHERE lower(btrim(email)) = lower($1)`, email).Scan(&recordCount); err != nil {
		t.Fatalf("count records after conflict: %v", err)
	}
	if recordCount != 1 {
		t.Fatalf("records after conflict = %d, want 1", recordCount)
	}
}

func TestIdempotentBulkRecordReplayDoesNotDuplicate(t *testing.T) {
	pool := isolatedPool(t)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	actorID, ctx := idempotencyActor(t, ctx, pool)
	store := NewStore(pool)
	endpoint := idempotencyEndpoint(t, ctx, NewWebhookStore(pool))

	inputs := []records.RecordInput{
		{Name: "Ada Lovelace", Email: fmt.Sprintf("idem-bulk-a-%d@example.test", testEmailCounter.Add(1))},
		{Name: "Grace Hopper", Email: fmt.Sprintf("idem-bulk-b-%d@example.test", testEmailCounter.Add(1))},
	}
	scope := records.IdempotencyKey{
		ActorKeyID: actorID,
		Operation:  records.OperationRecordBulkCreate,
		Key:        fmt.Sprintf("bulk-%d", testEmailCounter.Add(1)),
	}
	first, err := store.BulkCreateWithIdempotency(ctx, inputs, scope)
	if err != nil {
		t.Fatalf("first idempotent bulk create: %v", err)
	}
	if first.Status != http.StatusCreated || first.Replayed {
		t.Fatalf("first bulk result = %+v, want new 201", first)
	}
	var firstResponse struct {
		Records []records.Record `json:"records"`
	}
	if err := json.Unmarshal(first.Body, &firstResponse); err != nil || len(firstResponse.Records) != 2 {
		t.Fatalf("decode first bulk response: err=%v records=%+v", err, firstResponse.Records)
	}

	replay, err := store.BulkCreateWithIdempotency(ctx, inputs, scope)
	if err != nil {
		t.Fatalf("replayed bulk create: %v", err)
	}
	if !replay.Replayed || !bytes.Equal(replay.Body, first.Body) {
		t.Fatalf("bulk replay = %+v, want original body %s", replay, first.Body)
	}

	var recordCount, auditCount int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM atlas_records WHERE lower(btrim(email)) = ANY($1)`, []string{inputs[0].Email, inputs[1].Email}).Scan(&recordCount); err != nil {
		t.Fatalf("count bulk records: %v", err)
	}
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM atlas_audit_events WHERE action = 'record.created' AND resource_id = ANY($1)`,
		[]int64{firstResponse.Records[0].ID, firstResponse.Records[1].ID}).Scan(&auditCount); err != nil {
		t.Fatalf("count bulk audit events: %v", err)
	}
	deliveries, err := NewWebhookStore(pool).ListDeliveries(ctx, endpoint.ID, 10)
	if err != nil {
		t.Fatalf("list bulk deliveries: %v", err)
	}
	if recordCount != 2 || auditCount != 2 || len(deliveries) != 2 {
		t.Fatalf("bulk replay side effects = records:%d audits:%d deliveries:%d, want 2/2/2", recordCount, auditCount, len(deliveries))
	}

	if _, err := store.BulkCreateWithIdempotency(ctx, []records.RecordInput{{Name: "Alan Turing", Email: fmt.Sprintf("idem-bulk-c-%d@example.test", testEmailCounter.Add(1))}}, scope); !errors.Is(err, records.ErrIdempotencyConflict) {
		t.Fatalf("different bulk payload error = %v, want ErrIdempotencyConflict", err)
	}
}

func TestIdempotentConcurrentRequestsCreateOneRecord(t *testing.T) {
	pool := isolatedPool(t)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	actorID, ctx := idempotencyActor(t, ctx, pool)
	store := NewStore(pool)
	endpoint := idempotencyEndpoint(t, ctx, NewWebhookStore(pool))

	email := fmt.Sprintf("idem-concurrent-%d@example.test", testEmailCounter.Add(1))
	scope := records.IdempotencyKey{
		ActorKeyID: actorID,
		Operation:  records.OperationRecordCreate,
		Key:        fmt.Sprintf("concurrent-%d", testEmailCounter.Add(1)),
	}
	const attempts = 8
	type outcome struct {
		result records.IdempotentResult
		err    error
	}
	outcomes := make(chan outcome, attempts)
	start := make(chan struct{})
	var wg sync.WaitGroup
	for i := 0; i < attempts; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			result, err := store.CreateWithIdempotency(ctx, "Ada Lovelace", email, scope)
			outcomes <- outcome{result: result, err: err}
		}()
	}
	close(start)
	wg.Wait()
	close(outcomes)

	var successes []records.IdempotentResult
	inProgress := 0
	for outcome := range outcomes {
		switch {
		case outcome.err == nil:
			successes = append(successes, outcome.result)
		case errors.Is(outcome.err, records.ErrIdempotencyInProgress):
			inProgress++
		default:
			t.Fatalf("concurrent request error = %v, want success or in-progress", outcome.err)
		}
	}
	if len(successes) == 0 || inProgress+len(successes) != attempts {
		t.Fatalf("concurrent outcomes = successes:%d in-progress:%d, want at least one success and all accounted for", len(successes), inProgress)
	}
	newSuccesses := 0
	for _, success := range successes {
		if !success.Replayed {
			newSuccesses++
		}
		if !bytes.Equal(success.Body, successes[0].Body) {
			t.Fatalf("concurrent success bodies differ: %s vs %s", success.Body, successes[0].Body)
		}
	}
	if newSuccesses != 1 {
		t.Fatalf("new concurrent successes = %d, want exactly 1", newSuccesses)
	}

	var recordCount, auditCount, idempotencyCount int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM atlas_records WHERE lower(btrim(email)) = lower($1)`, email).Scan(&recordCount); err != nil {
		t.Fatalf("count concurrent records: %v", err)
	}
	var created records.Record
	if err := json.Unmarshal(successes[0].Body, &created); err != nil {
		t.Fatalf("decode concurrent response: %v", err)
	}
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM atlas_audit_events WHERE action = 'record.created' AND resource_id = $1`, created.ID).Scan(&auditCount); err != nil {
		t.Fatalf("count concurrent audit events by record: %v", err)
	}
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM atlas_idempotency_keys WHERE actor_key_id = $1 AND operation = $2 AND idempotency_key = $3`,
		scope.ActorKeyID, scope.Operation, scope.Key).Scan(&idempotencyCount); err != nil {
		t.Fatalf("count concurrent idempotency rows: %v", err)
	}
	deliveries, err := NewWebhookStore(pool).ListDeliveries(ctx, endpoint.ID, 10)
	if err != nil {
		t.Fatalf("list concurrent deliveries: %v", err)
	}
	if recordCount != 1 || auditCount != 1 || idempotencyCount != 1 || len(deliveries) != 1 {
		t.Fatalf("concurrent side effects = records:%d audits:%d idempotency:%d deliveries:%d, want 1/1/1/1", recordCount, auditCount, idempotencyCount, len(deliveries))
	}

	retry, err := store.CreateWithIdempotency(ctx, "Ada Lovelace", email, scope)
	if err != nil || !retry.Replayed || !bytes.Equal(retry.Body, successes[0].Body) {
		t.Fatalf("retry after concurrent requests = %+v, error = %v, want replay", retry, err)
	}
}

func TestIdempotentConcurrentDifferentPayloadsConflict(t *testing.T) {
	pool := isolatedPool(t)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	actorID, ctx := idempotencyActor(t, ctx, pool)
	store := NewStore(pool)

	scope := records.IdempotencyKey{
		ActorKeyID: actorID,
		Operation:  records.OperationRecordCreate,
		Key:        fmt.Sprintf("concurrent-different-%d", testEmailCounter.Add(1)),
	}
	payloads := []struct {
		name  string
		email string
	}{
		{"Ada Lovelace", fmt.Sprintf("idem-diff-a-%d@example.test", testEmailCounter.Add(1))},
		{"Grace Hopper", fmt.Sprintf("idem-diff-b-%d@example.test", testEmailCounter.Add(1))},
	}
	type outcome struct {
		err error
	}
	outcomes := make(chan outcome, len(payloads))
	start := make(chan struct{})
	var wg sync.WaitGroup
	for _, payload := range payloads {
		payload := payload
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			_, err := store.CreateWithIdempotency(ctx, payload.name, payload.email, scope)
			outcomes <- outcome{err: err}
		}()
	}
	close(start)
	wg.Wait()
	close(outcomes)

	successes, inProgress, conflicts := 0, 0, 0
	for outcome := range outcomes {
		switch {
		case outcome.err == nil:
			successes++
		case errors.Is(outcome.err, records.ErrIdempotencyInProgress):
			inProgress++
		case errors.Is(outcome.err, records.ErrIdempotencyConflict):
			conflicts++
		default:
			t.Fatalf("concurrent different payload error = %v", outcome.err)
		}
	}
	if successes != 1 || inProgress+conflicts != 1 {
		t.Fatalf("concurrent different outcomes = success:%d in-progress:%d conflict:%d, want 1/1/0 or 1/0/1", successes, inProgress, conflicts)
	}

	conflictCount := 0
	for _, payload := range payloads {
		if _, err := store.CreateWithIdempotency(ctx, payload.name, payload.email, scope); errors.Is(err, records.ErrIdempotencyConflict) {
			conflictCount++
		} else if err != nil {
			t.Fatalf("retry payload error = %v, want nil or ErrIdempotencyConflict", err)
		}
	}
	if conflictCount != 1 {
		t.Fatalf("retry conflict count = %d, want 1", conflictCount)
	}
	var recordCount int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM atlas_records WHERE lower(btrim(email)) = ANY($1)`, []string{payloads[0].email, payloads[1].email}).Scan(&recordCount); err != nil {
		t.Fatalf("count different payload records: %v", err)
	}
	if recordCount != 1 {
		t.Fatalf("different payload records = %d, want 1", recordCount)
	}
}

func TestIdempotentRequestReturnsInProgressWhileLockHeld(t *testing.T) {
	pool := isolatedPool(t)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	actorID, ctx := idempotencyActor(t, ctx, pool)
	store := NewStore(pool)

	scope := records.IdempotencyKey{
		ActorKeyID: actorID,
		Operation:  records.OperationRecordCreate,
		Key:        fmt.Sprintf("locked-%d", testEmailCounter.Add(1)),
	}
	lockTx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin lock transaction: %v", err)
	}
	if _, err := lockTx.Exec(ctx, `SELECT pg_advisory_xact_lock($1)`, idempotencyLockKey(scope)); err != nil {
		_ = lockTx.Rollback(context.Background())
		t.Fatalf("acquire idempotency lock: %v", err)
	}
	if _, err := store.CreateWithIdempotency(ctx, "Ada Lovelace", fmt.Sprintf("idem-locked-%d@example.test", testEmailCounter.Add(1)), scope); !errors.Is(err, records.ErrIdempotencyInProgress) {
		_ = lockTx.Rollback(context.Background())
		t.Fatalf("request while lock held = %v, want ErrIdempotencyInProgress", err)
	}
	if err := lockTx.Rollback(ctx); err != nil {
		t.Fatalf("release idempotency lock: %v", err)
	}

	result, err := store.CreateWithIdempotency(ctx, "Ada Lovelace", fmt.Sprintf("idem-unlocked-%d@example.test", testEmailCounter.Add(1)), scope)
	if err != nil || result.Replayed {
		t.Fatalf("request after lock release = %+v, error = %v, want new result", result, err)
	}
}

func TestIdempotencyRollbackAndRecovery(t *testing.T) {
	pool := isolatedPool(t)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	actorID, ctx := idempotencyActor(t, ctx, pool)
	store := NewStore(pool)
	endpoint := idempotencyEndpoint(t, ctx, NewWebhookStore(pool))
	scope := records.IdempotencyKey{
		ActorKeyID: actorID,
		Operation:  records.OperationRecordCreate,
		Key:        fmt.Sprintf("rollback-%d", testEmailCounter.Add(1)),
	}
	email := fmt.Sprintf("idem-rollback-%d@example.test", testEmailCounter.Add(1))

	installRejectAuditTrigger(t, pool)
	if _, err := store.CreateWithIdempotency(ctx, "Ada Lovelace", email, scope); !errors.Is(err, records.ErrUnavailable) {
		t.Fatalf("create with failing audit = %v, want ErrUnavailable", err)
	}
	var recordCount, idempotencyCount int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM atlas_records WHERE lower(btrim(email)) = lower($1)`, email).Scan(&recordCount); err != nil {
		t.Fatalf("count rolled-back records: %v", err)
	}
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM atlas_idempotency_keys WHERE actor_key_id = $1 AND operation = $2 AND idempotency_key = $3`,
		scope.ActorKeyID, scope.Operation, scope.Key).Scan(&idempotencyCount); err != nil {
		t.Fatalf("count rolled-back idempotency rows: %v", err)
	}
	if recordCount != 0 || idempotencyCount != 0 {
		t.Fatalf("rollback side effects = records:%d idempotency:%d, want 0/0", recordCount, idempotencyCount)
	}
	deliveries, err := NewWebhookStore(pool).ListDeliveries(ctx, endpoint.ID, 10)
	if err != nil {
		t.Fatalf("list deliveries after rollback: %v", err)
	}
	if len(deliveries) != 0 {
		t.Fatalf("deliveries after rollback = %d, want 0", len(deliveries))
	}

	if _, err := pool.Exec(ctx, `DROP TRIGGER reject_audit_insert ON atlas_audit_events`); err != nil {
		t.Fatalf("drop audit failure trigger: %v", err)
	}
	if _, err := pool.Exec(ctx, `DROP FUNCTION reject_audit_insert()`); err != nil {
		t.Fatalf("drop audit failure function: %v", err)
	}
	result, err := store.CreateWithIdempotency(ctx, "Ada Lovelace", email, scope)
	if err != nil || result.Replayed {
		t.Fatalf("retry after rollback = %+v, error = %v, want new result", result, err)
	}
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM atlas_records WHERE lower(btrim(email)) = lower($1)`, email).Scan(&recordCount); err != nil {
		t.Fatalf("count recovered records: %v", err)
	}
	if recordCount != 1 {
		t.Fatalf("records after recovery = %d, want 1", recordCount)
	}
	deliveries, err = NewWebhookStore(pool).ListDeliveries(ctx, endpoint.ID, 10)
	if err != nil {
		t.Fatalf("list deliveries after recovery: %v", err)
	}
	if len(deliveries) != 1 {
		t.Fatalf("deliveries after recovery = %d, want 1", len(deliveries))
	}
}

func TestIdempotencyRetentionAllowsKeyReuse(t *testing.T) {
	pool := isolatedPool(t)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	actorID, ctx := idempotencyActor(t, ctx, pool)
	store := NewStore(pool)
	scope := records.IdempotencyKey{
		ActorKeyID: actorID,
		Operation:  records.OperationRecordCreate,
		Key:        fmt.Sprintf("retention-%d", testEmailCounter.Add(1)),
	}
	firstEmail := fmt.Sprintf("idem-retain-a-%d@example.test", testEmailCounter.Add(1))
	if _, err := store.CreateWithIdempotency(ctx, "Ada Lovelace", firstEmail, scope); err != nil {
		t.Fatalf("first retention create: %v", err)
	}
	var completedAt, expiresAt time.Time
	if err := pool.QueryRow(ctx, `SELECT completed_at, expires_at FROM atlas_idempotency_keys
		WHERE actor_key_id = $1 AND operation = $2 AND idempotency_key = $3`,
		scope.ActorKeyID, scope.Operation, scope.Key).Scan(&completedAt, &expiresAt); err != nil {
		t.Fatalf("read idempotency retention: %v", err)
	}
	if retention := expiresAt.Sub(completedAt); retention < 23*time.Hour || retention > 25*time.Hour {
		t.Fatalf("idempotency retention = %v, want approximately 24h", retention)
	}

	if _, err := pool.Exec(ctx, `UPDATE atlas_idempotency_keys SET expires_at = now() - interval '1 second'
		WHERE actor_key_id = $1 AND operation = $2 AND idempotency_key = $3`,
		scope.ActorKeyID, scope.Operation, scope.Key); err != nil {
		t.Fatalf("expire idempotency key: %v", err)
	}
	secondEmail := fmt.Sprintf("idem-retain-b-%d@example.test", testEmailCounter.Add(1))
	result, err := store.CreateWithIdempotency(ctx, "Grace Hopper", secondEmail, scope)
	if err != nil || result.Replayed {
		t.Fatalf("create after retention expiry = %+v, error = %v, want new result", result, err)
	}
	var recordCount, idempotencyCount int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM atlas_records WHERE lower(btrim(email)) = ANY($1)`, []string{firstEmail, secondEmail}).Scan(&recordCount); err != nil {
		t.Fatalf("count retained records: %v", err)
	}
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM atlas_idempotency_keys WHERE actor_key_id = $1 AND operation = $2 AND idempotency_key = $3`,
		scope.ActorKeyID, scope.Operation, scope.Key).Scan(&idempotencyCount); err != nil {
		t.Fatalf("count retained idempotency rows: %v", err)
	}
	if recordCount != 2 || idempotencyCount != 1 {
		t.Fatalf("retention side effects = records:%d idempotency:%d, want 2/1", recordCount, idempotencyCount)
	}
}
