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
)

type Store struct {
	pool *pgxpool.Pool
}

func NewStore(pool *pgxpool.Pool) *Store {
	return &Store{pool: pool}
}

func (s *Store) Create(ctx context.Context, name, email string) (records.Record, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return records.Record{}, fmt.Errorf("%w: %v", records.ErrUnavailable, err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()

	const query = `INSERT INTO atlas_records (name, email) VALUES ($1, $2)
		RETURNING id, name, email, created_at`
	var record records.Record
	err = tx.QueryRow(ctx, query, name, email).Scan(&record.ID, &record.Name, &record.Email, &record.CreatedAt)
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
	if err := insertAuditEvent(ctx, tx, audit.Event{ActorKeyID: actorID, Action: "record.created", ResourceType: "record", ResourceID: &record.ID}); err != nil {
		return records.Record{}, fmt.Errorf("%w: audit record creation: %v", records.ErrUnavailable, err)
	}
	if err := enqueueRecordCreatedDeliveries(ctx, tx, record); err != nil {
		return records.Record{}, fmt.Errorf("%w: %v", records.ErrUnavailable, err)
	}
	if err := tx.Commit(ctx); err != nil {
		return records.Record{}, fmt.Errorf("%w: %v", records.ErrUnavailable, err)
	}
	return record, nil
}

func (s *Store) Get(ctx context.Context, id int64) (records.Record, error) {
	const query = `SELECT id, name, email, created_at FROM atlas_records WHERE id = $1`
	var record records.Record
	err := s.pool.QueryRow(ctx, query, id).Scan(&record.ID, &record.Name, &record.Email, &record.CreatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return records.Record{}, records.ErrNotFound
	}
	if err != nil {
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
	query := fmt.Sprintf(`SELECT id, name, email, created_at FROM atlas_records%s
ORDER BY created_at %s, id %s LIMIT %s`, where, direction, direction, addArgument(limit+1))

	rows, err := s.pool.Query(ctx, query, args...)
	if err != nil {
		return records.ListResult{}, fmt.Errorf("%w: %v", records.ErrUnavailable, err)
	}
	defer rows.Close()

	listed := make([]records.Record, 0, limit+1)
	for rows.Next() {
		var record records.Record
		if err := rows.Scan(&record.ID, &record.Name, &record.Email, &record.CreatedAt); err != nil {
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
