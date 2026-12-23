package postgres

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/otisjosh/Joseph-Otitigbe/internal/audit"
	"github.com/otisjosh/Joseph-Otitigbe/internal/auth"
	"github.com/otisjosh/Joseph-Otitigbe/internal/records"
	"github.com/otisjosh/Joseph-Otitigbe/internal/webhooks"
)

type WebhookStore struct {
	pool *pgxpool.Pool
}

func NewWebhookStore(pool *pgxpool.Pool) *WebhookStore {
	return &WebhookStore{pool: pool}
}

func (s *WebhookStore) CreateEndpoint(ctx context.Context, endpoint webhooks.Endpoint, secret string) (webhooks.Endpoint, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return webhooks.Endpoint{}, fmt.Errorf("%w: %v", webhooks.ErrUnavailable, err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()

	const query = `INSERT INTO atlas_webhook_endpoints (name, url, secret, event_types, created_by_key_id)
		VALUES ($1, $2, $3, $4, $5)
		RETURNING id, name, url, event_types, active, created_at, updated_at, created_by_key_id`
	created, err := scanEndpoint(tx.QueryRow(ctx, query, endpoint.Name, endpoint.URL, secret, endpoint.EventTypes, endpoint.CreatedByKeyID))
	if err != nil {
		return webhooks.Endpoint{}, fmt.Errorf("%w: %v", webhooks.ErrUnavailable, err)
	}
	details := map[string]string{"event_types": strings.Join(created.EventTypes, ",")}
	if err := insertAuditEvent(ctx, tx, audit.Event{
		ActorKeyID:   created.CreatedByKeyID,
		Action:       "webhook_endpoint.created",
		ResourceType: "webhook_endpoint",
		ResourceID:   &created.ID,
		Details:      details,
	}); err != nil {
		return webhooks.Endpoint{}, fmt.Errorf("%w: audit webhook endpoint creation: %v", webhooks.ErrUnavailable, err)
	}
	if err := tx.Commit(ctx); err != nil {
		return webhooks.Endpoint{}, fmt.Errorf("%w: %v", webhooks.ErrUnavailable, err)
	}
	return created, nil
}

func (s *WebhookStore) ListEndpoints(ctx context.Context) ([]webhooks.Endpoint, error) {
	rows, err := s.pool.Query(ctx, `SELECT id, name, url, event_types, active, created_at, updated_at, created_by_key_id
		FROM atlas_webhook_endpoints ORDER BY id`)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", webhooks.ErrUnavailable, err)
	}
	defer rows.Close()

	endpoints := make([]webhooks.Endpoint, 0)
	for rows.Next() {
		endpoint, err := scanEndpoint(rows)
		if err != nil {
			return nil, fmt.Errorf("%w: %v", webhooks.ErrUnavailable, err)
		}
		endpoints = append(endpoints, endpoint)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("%w: %v", webhooks.ErrUnavailable, err)
	}
	return endpoints, nil
}

func (s *WebhookStore) GetEndpoint(ctx context.Context, id int64) (webhooks.Endpoint, error) {
	endpoint, err := scanEndpoint(s.pool.QueryRow(ctx, `SELECT id, name, url, event_types, active, created_at, updated_at, created_by_key_id
		FROM atlas_webhook_endpoints WHERE id = $1`, id))
	if errors.Is(err, pgx.ErrNoRows) {
		return webhooks.Endpoint{}, webhooks.ErrNotFound
	}
	if err != nil {
		return webhooks.Endpoint{}, fmt.Errorf("%w: %v", webhooks.ErrUnavailable, err)
	}
	return endpoint, nil
}

func (s *WebhookStore) UpdateEndpoint(ctx context.Context, id int64, update webhooks.EndpointUpdate, actorID *int64) (webhooks.Endpoint, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return webhooks.Endpoint{}, fmt.Errorf("%w: %v", webhooks.ErrUnavailable, err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()

	args := []any{id}
	sets := make([]string, 0, 5)
	details := make(map[string]string)
	if update.Name != nil {
		args = append(args, *update.Name)
		sets = append(sets, fmt.Sprintf("name = $%d", len(args)))
		details["name_changed"] = "true"
	}
	if update.URL != nil {
		args = append(args, *update.URL)
		sets = append(sets, fmt.Sprintf("url = $%d", len(args)))
		details["url_changed"] = "true"
	}
	if update.EventTypes != nil {
		args = append(args, update.EventTypes)
		sets = append(sets, fmt.Sprintf("event_types = $%d", len(args)))
		details["event_types"] = strings.Join(update.EventTypes, ",")
	}
	if update.Active != nil {
		args = append(args, *update.Active)
		sets = append(sets, fmt.Sprintf("active = $%d", len(args)))
		details["active"] = strconv.FormatBool(*update.Active)
	}
	sets = append(sets, "updated_at = now()")

	query := `UPDATE atlas_webhook_endpoints SET ` + strings.Join(sets, ", ") + `
		WHERE id = $1
		RETURNING id, name, url, event_types, active, created_at, updated_at, created_by_key_id`
	endpoint, err := scanEndpoint(tx.QueryRow(ctx, query, args...))
	if errors.Is(err, pgx.ErrNoRows) {
		return webhooks.Endpoint{}, webhooks.ErrNotFound
	}
	if err != nil {
		return webhooks.Endpoint{}, fmt.Errorf("%w: %v", webhooks.ErrUnavailable, err)
	}
	if update.Active != nil && !*update.Active {
		if err := failPendingDeliveries(ctx, tx, id); err != nil {
			return webhooks.Endpoint{}, fmt.Errorf("%w: disable pending deliveries: %v", webhooks.ErrUnavailable, err)
		}
	}
	if err := insertAuditEvent(ctx, tx, audit.Event{
		ActorKeyID:   actorID,
		Action:       "webhook_endpoint.updated",
		ResourceType: "webhook_endpoint",
		ResourceID:   &endpoint.ID,
		Details:      details,
	}); err != nil {
		return webhooks.Endpoint{}, fmt.Errorf("%w: audit webhook endpoint update: %v", webhooks.ErrUnavailable, err)
	}
	if err := tx.Commit(ctx); err != nil {
		return webhooks.Endpoint{}, fmt.Errorf("%w: %v", webhooks.ErrUnavailable, err)
	}
	return endpoint, nil
}

func (s *WebhookStore) RotateEndpointSecret(ctx context.Context, id int64, secret string, actorID *int64) (webhooks.Endpoint, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return webhooks.Endpoint{}, fmt.Errorf("%w: %v", webhooks.ErrUnavailable, err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()

	var active bool
	err = tx.QueryRow(ctx, `SELECT active FROM atlas_webhook_endpoints WHERE id = $1 FOR UPDATE`, id).Scan(&active)
	if errors.Is(err, pgx.ErrNoRows) {
		return webhooks.Endpoint{}, webhooks.ErrNotFound
	}
	if err != nil {
		return webhooks.Endpoint{}, fmt.Errorf("%w: %v", webhooks.ErrUnavailable, err)
	}
	if !active {
		return webhooks.Endpoint{}, webhooks.ErrEndpointInactive
	}

	endpoint, err := scanEndpoint(tx.QueryRow(ctx, `UPDATE atlas_webhook_endpoints
		SET secret = $2, updated_at = now() WHERE id = $1
		RETURNING id, name, url, event_types, active, created_at, updated_at, created_by_key_id`, id, secret))
	if err != nil {
		return webhooks.Endpoint{}, fmt.Errorf("%w: %v", webhooks.ErrUnavailable, err)
	}
	if _, err := tx.Exec(ctx, `UPDATE atlas_webhook_deliveries
		SET status = 'failed', last_error = 'secret rotated', updated_at = now(),
			claim_token = NULL, claimed_until = NULL
		WHERE endpoint_id = $1 AND status IN ('pending', 'delivering')`, id); err != nil {
		return webhooks.Endpoint{}, fmt.Errorf("%w: fail pending deliveries: %v", webhooks.ErrUnavailable, err)
	}
	if err := insertAuditEvent(ctx, tx, audit.Event{
		ActorKeyID:   actorID,
		Action:       "webhook_endpoint.secret_rotated",
		ResourceType: "webhook_endpoint",
		ResourceID:   &endpoint.ID,
		Details:      map[string]string{},
	}); err != nil {
		return webhooks.Endpoint{}, fmt.Errorf("%w: audit webhook secret rotation: %v", webhooks.ErrUnavailable, err)
	}
	if err := tx.Commit(ctx); err != nil {
		return webhooks.Endpoint{}, fmt.Errorf("%w: %v", webhooks.ErrUnavailable, err)
	}
	return endpoint, nil
}

func (s *WebhookStore) DeleteEndpoint(ctx context.Context, id int64, actorID *int64) (webhooks.Endpoint, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return webhooks.Endpoint{}, fmt.Errorf("%w: %v", webhooks.ErrUnavailable, err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()

	endpoint, err := scanEndpoint(tx.QueryRow(ctx, `UPDATE atlas_webhook_endpoints
		SET active = false, updated_at = now() WHERE id = $1 AND active
		RETURNING id, name, url, event_types, active, created_at, updated_at, created_by_key_id`, id))
	if errors.Is(err, pgx.ErrNoRows) {
		return webhooks.Endpoint{}, webhooks.ErrNotFound
	}
	if err != nil {
		return webhooks.Endpoint{}, fmt.Errorf("%w: %v", webhooks.ErrUnavailable, err)
	}
	if err := failPendingDeliveries(ctx, tx, id); err != nil {
		return webhooks.Endpoint{}, fmt.Errorf("%w: disable pending deliveries: %v", webhooks.ErrUnavailable, err)
	}
	if err := insertAuditEvent(ctx, tx, audit.Event{
		ActorKeyID:   actorID,
		Action:       "webhook_endpoint.deleted",
		ResourceType: "webhook_endpoint",
		ResourceID:   &endpoint.ID,
		Details:      map[string]string{},
	}); err != nil {
		return webhooks.Endpoint{}, fmt.Errorf("%w: audit webhook endpoint deletion: %v", webhooks.ErrUnavailable, err)
	}
	if err := tx.Commit(ctx); err != nil {
		return webhooks.Endpoint{}, fmt.Errorf("%w: %v", webhooks.ErrUnavailable, err)
	}
	return endpoint, nil
}

func failPendingDeliveries(ctx context.Context, tx pgx.Tx, endpointID int64) error {
	_, err := tx.Exec(ctx, `UPDATE atlas_webhook_deliveries
		SET status = 'failed', last_error = 'endpoint disabled', updated_at = now(),
			claim_token = NULL, claimed_until = NULL
		WHERE endpoint_id = $1 AND status IN ('pending', 'delivering')`, endpointID)
	return err
}

// CountDeliveryStatuses returns aggregate queue depth without endpoint,
// delivery, event, or customer identifiers. It is used by the metrics poller.
// Separate status predicates let the planner use the existing partial indexes
// instead of scanning every retained succeeded and failed delivery.
func (s *WebhookStore) CountDeliveryStatuses(ctx context.Context) (pending, delivering int64, err error) {
	if err := s.pool.QueryRow(ctx, `SELECT
		(SELECT count(*) FROM atlas_webhook_deliveries WHERE status = 'pending') AS pending,
		(SELECT count(*) FROM atlas_webhook_deliveries WHERE status = 'delivering') AS delivering`).Scan(&pending, &delivering); err != nil {
		return 0, 0, fmt.Errorf("%w: %v", webhooks.ErrUnavailable, err)
	}
	return pending, delivering, nil
}

func (s *WebhookStore) ListDeliveries(ctx context.Context, endpointID int64, limit int) ([]webhooks.Delivery, error) {
	if limit <= 0 {
		limit = webhooks.DefaultDeliveryLimit
	}
	if limit > webhooks.MaxDeliveryLimit {
		limit = webhooks.MaxDeliveryLimit
	}
	var exists bool
	if err := s.pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM atlas_webhook_endpoints WHERE id = $1)`, endpointID).Scan(&exists); err != nil {
		return nil, fmt.Errorf("%w: %v", webhooks.ErrUnavailable, err)
	}
	if !exists {
		return nil, webhooks.ErrNotFound
	}
	rows, err := s.pool.Query(ctx, `SELECT id, endpoint_id, event_id, event_type, status, attempts,
		next_attempt_at, last_error, created_at, updated_at, delivered_at
		FROM atlas_webhook_deliveries WHERE endpoint_id = $1 ORDER BY id DESC LIMIT $2`, endpointID, limit)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", webhooks.ErrUnavailable, err)
	}
	defer rows.Close()

	deliveries := make([]webhooks.Delivery, 0)
	for rows.Next() {
		delivery, err := scanDelivery(rows)
		if err != nil {
			return nil, fmt.Errorf("%w: %v", webhooks.ErrUnavailable, err)
		}
		deliveries = append(deliveries, delivery)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("%w: %v", webhooks.ErrUnavailable, err)
	}
	return deliveries, nil
}

func (s *WebhookStore) ReplayDelivery(ctx context.Context, endpointID, deliveryID int64) (webhooks.Delivery, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return webhooks.Delivery{}, fmt.Errorf("%w: %v", webhooks.ErrUnavailable, err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()

	var active bool
	err = tx.QueryRow(ctx, `SELECT active FROM atlas_webhook_endpoints WHERE id = $1`, endpointID).Scan(&active)
	if errors.Is(err, pgx.ErrNoRows) {
		return webhooks.Delivery{}, webhooks.ErrNotFound
	}
	if err != nil {
		return webhooks.Delivery{}, fmt.Errorf("%w: %v", webhooks.ErrUnavailable, err)
	}
	if !active {
		return webhooks.Delivery{}, webhooks.ErrEndpointInactive
	}

	var status string
	err = tx.QueryRow(ctx, `SELECT status FROM atlas_webhook_deliveries
		WHERE id = $2 AND endpoint_id = $1 FOR UPDATE`, endpointID, deliveryID).Scan(&status)
	if errors.Is(err, pgx.ErrNoRows) {
		return webhooks.Delivery{}, webhooks.ErrDeliveryNotFound
	}
	if err != nil {
		return webhooks.Delivery{}, fmt.Errorf("%w: %v", webhooks.ErrUnavailable, err)
	}
	if status != "failed" && status != "succeeded" {
		return webhooks.Delivery{}, webhooks.ErrDeliveryNotReplayable
	}

	row := tx.QueryRow(ctx, `UPDATE atlas_webhook_deliveries
		SET status = 'pending', attempts = 0, next_attempt_at = now(),
			last_error = NULL, delivered_at = NULL, updated_at = now(),
			claim_token = NULL, claimed_until = NULL
		WHERE id = $2 AND endpoint_id = $1
		RETURNING id, endpoint_id, event_id, event_type, status, attempts,
			next_attempt_at, last_error, created_at, updated_at, delivered_at`, endpointID, deliveryID)
	delivery, err := scanDelivery(row)
	if err != nil {
		return webhooks.Delivery{}, fmt.Errorf("%w: %v", webhooks.ErrUnavailable, err)
	}

	var actorID *int64
	if principal, ok := auth.PrincipalFromContext(ctx); ok {
		actorID = &principal.KeyID
	}
	if err := insertAuditEvent(ctx, tx, audit.Event{
		ActorKeyID:   actorID,
		Action:       "webhook_delivery.replayed",
		ResourceType: "webhook_endpoint",
		ResourceID:   &endpointID,
		Details:      map[string]string{"delivery_id": fmt.Sprintf("%d", deliveryID)},
	}); err != nil {
		return webhooks.Delivery{}, fmt.Errorf("%w: audit webhook delivery replay: %v", webhooks.ErrUnavailable, err)
	}
	if err := tx.Commit(ctx); err != nil {
		return webhooks.Delivery{}, fmt.Errorf("%w: %v", webhooks.ErrUnavailable, err)
	}
	return delivery, nil
}

func (s *WebhookStore) ClaimDeliveries(ctx context.Context, limit int, lease time.Duration) ([]webhooks.DeliveryJob, error) {
	if limit <= 0 {
		limit = 10
	}
	if lease <= 0 {
		lease = 5 * time.Minute
	}
	const query = `WITH due AS (
		SELECT d.id FROM atlas_webhook_deliveries d
		JOIN atlas_webhook_endpoints e ON e.id = d.endpoint_id
		WHERE e.active AND (
			(d.status = 'pending' AND d.next_attempt_at <= now()) OR
			(d.status = 'delivering' AND (d.claimed_until IS NULL OR d.claimed_until <= now()))
		)
		ORDER BY d.next_attempt_at, d.id
		FOR UPDATE OF d SKIP LOCKED
		LIMIT $1
	)
	UPDATE atlas_webhook_deliveries d
	SET status = 'delivering', attempts = d.attempts + 1, updated_at = now(),
		claim_token = gen_random_uuid(),
		claimed_until = now() + ($2::bigint * interval '1 microsecond')
	FROM due, atlas_webhook_endpoints e
	WHERE d.id = due.id AND e.id = d.endpoint_id
	RETURNING d.id, d.endpoint_id, d.event_id, d.event_type, d.status, d.attempts,
		d.next_attempt_at, d.last_error, d.created_at, d.updated_at, d.delivered_at,
		d.payload, e.url, e.secret, d.claim_token`
	rows, err := s.pool.Query(ctx, query, limit, lease.Microseconds())
	if err != nil {
		return nil, fmt.Errorf("%w: %v", webhooks.ErrUnavailable, err)
	}
	defer rows.Close()

	jobs := make([]webhooks.DeliveryJob, 0)
	for rows.Next() {
		job, err := scanDeliveryJob(rows)
		if err != nil {
			return nil, fmt.Errorf("%w: %v", webhooks.ErrUnavailable, err)
		}
		jobs = append(jobs, job)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("%w: %v", webhooks.ErrUnavailable, err)
	}
	return jobs, nil
}

func (s *WebhookStore) CompleteDelivery(ctx context.Context, id int64, claimToken string) error {
	tag, err := s.pool.Exec(ctx, `UPDATE atlas_webhook_deliveries
		SET status = 'succeeded', delivered_at = now(), last_error = NULL, updated_at = now(),
			claim_token = NULL, claimed_until = NULL
		WHERE id = $1 AND status = 'delivering' AND claim_token = $2`, id, claimToken)
	if err != nil {
		return fmt.Errorf("%w: %v", webhooks.ErrUnavailable, err)
	}
	if tag.RowsAffected() == 0 {
		return webhooks.ErrClaimLost
	}
	return nil
}

func (s *WebhookStore) FailDelivery(ctx context.Context, id int64, claimToken string, nextAttempt time.Time, lastError string, final bool) error {
	status := "pending"
	if final {
		status = "failed"
	}
	tag, err := s.pool.Exec(ctx, `UPDATE atlas_webhook_deliveries
		SET status = $3, next_attempt_at = $4, last_error = $5, updated_at = now(),
			claim_token = NULL, claimed_until = NULL
		WHERE id = $1 AND status = 'delivering' AND claim_token = $2`, id, claimToken, status, nextAttempt.UTC(), lastError)
	if err != nil {
		return fmt.Errorf("%w: %v", webhooks.ErrUnavailable, err)
	}
	if tag.RowsAffected() == 0 {
		return webhooks.ErrClaimLost
	}
	return nil
}

func enqueueRecordEventDeliveries(ctx context.Context, tx pgx.Tx, eventType string, record records.Record) error {
	event, payload, err := webhooks.NewRecordEvent(eventType, record.ID, record.Name, record.Email, record.CreatedAt, record.UpdatedAt)
	if err != nil {
		return fmt.Errorf("build %s event: %w", eventType, err)
	}
	if _, err := tx.Exec(ctx, `INSERT INTO atlas_webhook_deliveries (endpoint_id, event_id, event_type, payload)
		SELECT id, $1, $2, $3 FROM atlas_webhook_endpoints
		WHERE active AND $2 = ANY(event_types)`, event.ID, event.Type, payload); err != nil {
		return fmt.Errorf("enqueue %s deliveries: %w", eventType, err)
	}
	return nil
}

func scanEndpoint(row rowScanner) (webhooks.Endpoint, error) {
	var endpoint webhooks.Endpoint
	var createdBy pgtype.Int8
	err := row.Scan(&endpoint.ID, &endpoint.Name, &endpoint.URL, &endpoint.EventTypes, &endpoint.Active, &endpoint.CreatedAt, &endpoint.UpdatedAt, &createdBy)
	if err != nil {
		return webhooks.Endpoint{}, err
	}
	if createdBy.Valid {
		endpoint.CreatedByKeyID = &createdBy.Int64
	}
	return endpoint, nil
}

func scanDelivery(row rowScanner) (webhooks.Delivery, error) {
	var delivery webhooks.Delivery
	var lastError pgtype.Text
	var deliveredAt pgtype.Timestamptz
	err := row.Scan(&delivery.ID, &delivery.EndpointID, &delivery.EventID, &delivery.EventType,
		&delivery.Status, &delivery.Attempts, &delivery.NextAttemptAt, &lastError,
		&delivery.CreatedAt, &delivery.UpdatedAt, &deliveredAt)
	if err != nil {
		return webhooks.Delivery{}, err
	}
	if lastError.Valid {
		delivery.LastError = &lastError.String
	}
	if deliveredAt.Valid {
		value := deliveredAt.Time
		delivery.DeliveredAt = &value
	}
	return delivery, nil
}

func scanDeliveryJob(row rowScanner) (webhooks.DeliveryJob, error) {
	var job webhooks.DeliveryJob
	var lastError pgtype.Text
	var deliveredAt pgtype.Timestamptz
	var claimToken pgtype.UUID
	err := row.Scan(&job.ID, &job.EndpointID, &job.EventID, &job.EventType, &job.Status,
		&job.Attempts, &job.NextAttemptAt, &lastError, &job.CreatedAt, &job.UpdatedAt,
		&deliveredAt, &job.Payload, &job.URL, &job.Secret, &claimToken)
	if err != nil {
		return webhooks.DeliveryJob{}, err
	}
	if lastError.Valid {
		job.LastError = &lastError.String
	}
	if deliveredAt.Valid {
		value := deliveredAt.Time
		job.DeliveredAt = &value
	}
	if claimToken.Valid {
		job.ClaimToken = claimToken.String()
	}
	return job, nil
}
