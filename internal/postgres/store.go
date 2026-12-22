package postgres

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/otisjosh/Joseph-Otitigbe/internal/audit"
	"github.com/otisjosh/Joseph-Otitigbe/internal/auth"
	"github.com/otisjosh/Joseph-Otitigbe/internal/records"
	"github.com/otisjosh/Joseph-Otitigbe/internal/webhooks"
)

type Store struct {
	pool *pgxpool.Pool
}

func NewStore(pool *pgxpool.Pool) *Store {
	return &Store{pool: pool}
}

func (s *Store) Create(ctx context.Context, name, email string) (records.Record, error) {
	created, err := s.BulkCreate(ctx, []records.RecordInput{{Name: name, Email: email}})
	if err != nil {
		return records.Record{}, err
	}
	return created[0], nil
}

func (s *Store) BulkCreate(ctx context.Context, inputs []records.RecordInput) ([]records.Record, error) {
	normalized, err := normalizeRecordInputs(inputs)
	if err != nil {
		return nil, err
	}

	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", records.ErrUnavailable, err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()

	created, err := insertRecords(ctx, tx, normalized)
	if err != nil {
		return nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, fmt.Errorf("%w: %v", records.ErrUnavailable, err)
	}
	return created, nil
}

func normalizeRecordInputs(inputs []records.RecordInput) ([]records.RecordInput, error) {
	if len(inputs) == 0 || len(inputs) > records.MaxBulkRecords {
		return nil, records.ErrInvalidRecord
	}
	normalized := make([]records.RecordInput, len(inputs))
	for i, input := range inputs {
		name, email, err := records.ValidateRecord(input.Name, input.Email)
		if err != nil {
			return nil, err
		}
		normalized[i] = records.RecordInput{Name: name, Email: email}
	}
	return normalized, nil
}

func insertRecords(ctx context.Context, tx pgx.Tx, normalized []records.RecordInput) ([]records.Record, error) {
	var actorID *int64
	if principal, ok := auth.PrincipalFromContext(ctx); ok {
		actorID = &principal.KeyID
	}
	created := make([]records.Record, 0, len(normalized))
	for _, input := range normalized {
		const query = `INSERT INTO atlas_records (name, email) VALUES ($1, $2)
			RETURNING id, name, email, created_at, updated_at`
		var record records.Record
		err := tx.QueryRow(ctx, query, input.Name, input.Email).Scan(&record.ID, &record.Name, &record.Email, &record.CreatedAt, &record.UpdatedAt)
		if err != nil {
			var pgErr *pgconn.PgError
			if errors.As(err, &pgErr) && pgErr.Code == "23505" {
				return nil, records.ErrDuplicate
			}
			return nil, fmt.Errorf("%w: %v", records.ErrUnavailable, err)
		}
		if err := insertAuditEvent(ctx, tx, audit.Event{ActorKeyID: actorID, Action: "record.created", ResourceType: "record", ResourceID: &record.ID}); err != nil {
			return nil, fmt.Errorf("%w: audit record creation: %v", records.ErrUnavailable, err)
		}
		if err := enqueueRecordEventDeliveries(ctx, tx, webhooks.EventRecordCreated, record); err != nil {
			return nil, fmt.Errorf("%w: %v", records.ErrUnavailable, err)
		}
		created = append(created, record)
	}
	return created, nil
}

func (s *Store) Get(ctx context.Context, id int64) (records.Record, error) {
	const query = `SELECT id, name, email, created_at, updated_at FROM atlas_records WHERE id = $1`
	var record records.Record
	err := s.pool.QueryRow(ctx, query, id).Scan(&record.ID, &record.Name, &record.Email, &record.CreatedAt, &record.UpdatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return records.Record{}, records.ErrNotFound
	}
	if err != nil {
		return records.Record{}, fmt.Errorf("%w: %v", records.ErrUnavailable, err)
	}
	return record, nil
}

func (s *Store) Update(ctx context.Context, id int64, input records.UpdateInput) (records.Record, error) {
	input, err := records.ValidateUpdate(input)
	if err != nil {
		return records.Record{}, err
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return records.Record{}, fmt.Errorf("%w: %v", records.ErrUnavailable, err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()

	const query = `UPDATE atlas_records
		SET name = COALESCE($2::text, name), email = COALESCE($3::text, email), updated_at = now()
		WHERE id = $1
		RETURNING id, name, email, created_at, updated_at`
	var record records.Record
	err = tx.QueryRow(ctx, query, id, input.Name, input.Email).Scan(&record.ID, &record.Name, &record.Email, &record.CreatedAt, &record.UpdatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return records.Record{}, records.ErrNotFound
	}
	if err != nil {
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == "23505" {
			return records.Record{}, records.ErrDuplicate
		}
		return records.Record{}, fmt.Errorf("%w: %v", records.ErrUnavailable, err)
	}

	var actorID *int64
	if principal, ok := auth.PrincipalFromContext(ctx); ok {
		actorID = &principal.KeyID
	}
	fields := make([]string, 0, 2)
	if input.Name != nil {
		fields = append(fields, "name")
	}
	if input.Email != nil {
		fields = append(fields, "email")
	}
	if err := insertAuditEvent(ctx, tx, audit.Event{
		ActorKeyID:   actorID,
		Action:       "record.updated",
		ResourceType: "record",
		ResourceID:   &record.ID,
		Details:      map[string]string{"fields": strings.Join(fields, ",")},
	}); err != nil {
		return records.Record{}, fmt.Errorf("%w: audit record update: %v", records.ErrUnavailable, err)
	}
	if err := enqueueRecordEventDeliveries(ctx, tx, webhooks.EventRecordUpdated, record); err != nil {
		return records.Record{}, fmt.Errorf("%w: %v", records.ErrUnavailable, err)
	}
	if err := tx.Commit(ctx); err != nil {
		return records.Record{}, fmt.Errorf("%w: %v", records.ErrUnavailable, err)
	}
	return record, nil
}

func (s *Store) Delete(ctx context.Context, id int64) (records.Record, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return records.Record{}, fmt.Errorf("%w: %v", records.ErrUnavailable, err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()

	var record records.Record
	err = tx.QueryRow(ctx, `DELETE FROM atlas_records WHERE id = $1
		RETURNING id, name, email, created_at, updated_at`, id).Scan(&record.ID, &record.Name, &record.Email, &record.CreatedAt, &record.UpdatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return records.Record{}, records.ErrNotFound
	}
	if err != nil {
		return records.Record{}, fmt.Errorf("%w: %v", records.ErrUnavailable, err)
	}

	var actorID *int64
	if principal, ok := auth.PrincipalFromContext(ctx); ok {
		actorID = &principal.KeyID
	}
	if err := insertAuditEvent(ctx, tx, audit.Event{
		ActorKeyID:   actorID,
		Action:       "record.deleted",
		ResourceType: "record",
		ResourceID:   &record.ID,
		Details:      map[string]string{},
	}); err != nil {
		return records.Record{}, fmt.Errorf("%w: audit record deletion: %v", records.ErrUnavailable, err)
	}
	if err := enqueueRecordEventDeliveries(ctx, tx, webhooks.EventRecordDeleted, record); err != nil {
		return records.Record{}, fmt.Errorf("%w: %v", records.ErrUnavailable, err)
	}
	if err := tx.Commit(ctx); err != nil {
		return records.Record{}, fmt.Errorf("%w: %v", records.ErrUnavailable, err)
	}
	return record, nil
}

func (s *Store) List(ctx context.Context, options records.ListOptions) (records.ListResult, error) {
	limit := options.Limit
	if limit <= 0 {
		limit = records.DefaultListLimit
	}
	if limit > records.MaxListLimit {
		limit = records.MaxListLimit
	}

	args := make([]any, 0, 10)
	addArgument := func(value any) string {
		args = append(args, value)
		return fmt.Sprintf("$%d", len(args))
	}
	conditions := make([]string, 0, 6)
	if search := strings.TrimSpace(options.Search); search != "" {
		pattern := addArgument(strings.ToLower(search))
		conditions = append(conditions, fmt.Sprintf("(strpos(lower(name), %s) > 0 OR strpos(lower(email), %s) > 0)", pattern, pattern))
	}
	if name := strings.TrimSpace(options.Name); name != "" {
		conditions = append(conditions, fmt.Sprintf("strpos(lower(name), %s) > 0", addArgument(strings.ToLower(name))))
	}
	if email := strings.TrimSpace(options.Email); email != "" {
		conditions = append(conditions, fmt.Sprintf("strpos(lower(email), %s) > 0", addArgument(strings.ToLower(email))))
	}
	if options.CreatedAfter != nil {
		conditions = append(conditions, fmt.Sprintf("created_at >= %s", addArgument(options.CreatedAfter.UTC())))
	}
	if options.CreatedBefore != nil {
		conditions = append(conditions, fmt.Sprintf("created_at <= %s", addArgument(options.CreatedBefore.UTC())))
	}
	if options.After != nil {
		operator := "<"
		if options.Ascending {
			operator = ">"
		}
		createdAt := addArgument(options.After.CreatedAt.UTC())
		id := addArgument(options.After.ID)
		conditions = append(conditions, fmt.Sprintf("(created_at, id) %s (%s, %s)", operator, createdAt, id))
	}

	where := ""
	if len(conditions) > 0 {
		where = " WHERE " + strings.Join(conditions, " AND ")
	}
	direction := "DESC"
	if options.Ascending {
		direction = "ASC"
	}
	query := fmt.Sprintf(`SELECT id, name, email, created_at, updated_at FROM atlas_records%s
ORDER BY created_at %s, id %s LIMIT %s`, where, direction, direction, addArgument(limit+1))

	rows, err := s.pool.Query(ctx, query, args...)
	if err != nil {
		return records.ListResult{}, fmt.Errorf("%w: %v", records.ErrUnavailable, err)
	}
	defer rows.Close()

	listed := make([]records.Record, 0, limit+1)
	for rows.Next() {
		var record records.Record
		if err := rows.Scan(&record.ID, &record.Name, &record.Email, &record.CreatedAt, &record.UpdatedAt); err != nil {
			return records.ListResult{}, fmt.Errorf("%w: %v", records.ErrUnavailable, err)
		}
		listed = append(listed, record)
	}
	if err := rows.Err(); err != nil {
		return records.ListResult{}, fmt.Errorf("%w: %v", records.ErrUnavailable, err)
	}

	result := records.ListResult{Records: listed}
	if len(listed) > limit {
		result.Records = listed[:limit]
		last := result.Records[limit-1]
		result.Next = &records.Cursor{CreatedAt: last.CreatedAt, ID: last.ID}
	}
	return result, nil
}
