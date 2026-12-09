package records

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"
)

const (
	DefaultListLimit = 50
	MaxListLimit     = 200
	maxFilterLength  = 200
)

type Cursor struct {
	CreatedAt time.Time `json:"created_at"`
	ID        int64     `json:"id"`
}

type ListOptions struct {
	Search        string
	Name          string
	Email         string
	CreatedAfter  *time.Time
	CreatedBefore *time.Time
	Limit         int
	After         *Cursor
	Ascending     bool
}

type ListResult struct {
	Records []Record
	Next    *Cursor
}

func (s *Store) List(ctx context.Context, options ListOptions) (ListResult, error) {
	if err := ctx.Err(); err != nil {
		return ListResult{}, err
	}
	limit := options.Limit
	if limit <= 0 {
		limit = DefaultListLimit
	}
	if limit > MaxListLimit {
		limit = MaxListLimit
	}
	search := strings.ToLower(strings.TrimSpace(options.Search))
	name := strings.ToLower(strings.TrimSpace(options.Name))
	email := strings.ToLower(strings.TrimSpace(options.Email))

	s.mu.RLock()
	matched := make([]Record, 0, len(s.records))
	for _, record := range s.records {
		if search != "" &&
			!strings.Contains(strings.ToLower(record.Name), search) &&
			!strings.Contains(strings.ToLower(record.Email), search) {
			continue
		}
		if name != "" && !strings.Contains(strings.ToLower(record.Name), name) {
			continue
		}
		if email != "" && !strings.Contains(strings.ToLower(record.Email), email) {
			continue
		}
		if options.CreatedAfter != nil && record.CreatedAt.Before(*options.CreatedAfter) {
			continue
		}
		if options.CreatedBefore != nil && record.CreatedAt.After(*options.CreatedBefore) {
			continue
		}
		if options.After != nil && !recordAfterCursor(record, *options.After, options.Ascending) {
			continue
		}
		matched = append(matched, record)
	}
	s.mu.RUnlock()

	sort.Slice(matched, func(i, j int) bool {
		if matched[i].CreatedAt.Equal(matched[j].CreatedAt) {
			if options.Ascending {
				return matched[i].ID < matched[j].ID
			}
			return matched[i].ID > matched[j].ID
		}
		if options.Ascending {
			return matched[i].CreatedAt.Before(matched[j].CreatedAt)
		}
		return matched[i].CreatedAt.After(matched[j].CreatedAt)
	})

	result := ListResult{Records: matched}
	if len(matched) > limit {
		result.Records = matched[:limit]
		last := result.Records[limit-1]
		result.Next = &Cursor{CreatedAt: last.CreatedAt, ID: last.ID}
	}
	return result, nil
}

func recordAfterCursor(record Record, cursor Cursor, ascending bool) bool {
	if ascending {
		return record.CreatedAt.After(cursor.CreatedAt) ||
			(record.CreatedAt.Equal(cursor.CreatedAt) && record.ID > cursor.ID)
	}
	return record.CreatedAt.Before(cursor.CreatedAt) ||
		(record.CreatedAt.Equal(cursor.CreatedAt) && record.ID < cursor.ID)
}

type invalidQueryError struct {
	code    string
	message string
}

func (e *invalidQueryError) Error() string { return e.message }

func parseListOptions(values url.Values) (ListOptions, error) {
	allowed := map[string]bool{
		"q": true, "name": true, "email": true, "created_after": true,
		"created_before": true, "limit": true, "cursor": true, "order": true,
	}
	for key, entries := range values {
		if !allowed[key] {
			return ListOptions{}, &invalidQueryError{code: "invalid_query", message: fmt.Sprintf("unknown query parameter %q", key)}
		}
		if len(entries) != 1 {
			return ListOptions{}, &invalidQueryError{code: "invalid_query", message: fmt.Sprintf("query parameter %q may only be specified once", key)}
		}
	}

	options := ListOptions{Limit: DefaultListLimit}
	for _, field := range []struct {
		key string
		dst *string
	}{
		{"q", &options.Search},
		{"name", &options.Name},
		{"email", &options.Email},
	} {
		value := strings.TrimSpace(values.Get(field.key))
		if len(value) > maxFilterLength {
			return ListOptions{}, &invalidQueryError{code: "invalid_query", message: fmt.Sprintf("%s must be at most %d characters", field.key, maxFilterLength)}
		}
		*field.dst = value
	}

	if raw := values.Get("limit"); raw != "" {
		limit, err := strconv.Atoi(raw)
		if err != nil || limit < 1 || limit > MaxListLimit {
			return ListOptions{}, &invalidQueryError{code: "invalid_limit", message: fmt.Sprintf("limit must be between 1 and %d", MaxListLimit)}
		}
		options.Limit = limit
	}

	if raw := values.Get("order"); raw != "" {
		switch strings.ToLower(raw) {
		case "asc":
			options.Ascending = true
		case "desc":
			options.Ascending = false
		default:
			return ListOptions{}, &invalidQueryError{code: "invalid_order", message: "order must be asc or desc"}
		}
	}

	if raw := values.Get("cursor"); raw != "" {
		cursor, err := decodeCursor(raw)
		if err != nil {
			return ListOptions{}, &invalidQueryError{code: "invalid_cursor", message: "cursor is invalid"}
		}
		options.After = &cursor
	}

	for _, field := range []struct {
		key string
		dst **time.Time
	}{
		{"created_after", &options.CreatedAfter},
		{"created_before", &options.CreatedBefore},
	} {
		raw := values.Get(field.key)
		if raw == "" {
			continue
		}
		parsed, err := time.Parse(time.RFC3339, raw)
		if err != nil {
			return ListOptions{}, &invalidQueryError{code: "invalid_timestamp", message: fmt.Sprintf("%s must be an RFC 3339 timestamp", field.key)}
		}
		parsed = parsed.UTC()
		*field.dst = &parsed
	}
	if options.CreatedAfter != nil && options.CreatedBefore != nil && options.CreatedAfter.After(*options.CreatedBefore) {
		return ListOptions{}, &invalidQueryError{code: "invalid_time_range", message: "created_after must not be after created_before"}
	}
	return options, nil
}

func encodeCursor(cursor Cursor) string {
	encoded, err := json.Marshal(cursor)
	if err != nil {
		return ""
	}
	return base64.RawURLEncoding.EncodeToString(encoded)
}

func decodeCursor(raw string) (Cursor, error) {
	decoded, err := base64.RawURLEncoding.DecodeString(raw)
	if err != nil {
		return Cursor{}, err
	}
	decoder := json.NewDecoder(bytes.NewReader(decoded))
	decoder.DisallowUnknownFields()
	var cursor Cursor
	if err := decoder.Decode(&cursor); err != nil {
		return Cursor{}, err
	}
	if err := decoder.Decode(&struct{}{}); !errors.Is(err, io.EOF) {
		return Cursor{}, errors.New("cursor must contain exactly one object")
	}
	if cursor.ID < 1 || cursor.CreatedAt.IsZero() {
		return Cursor{}, errors.New("cursor is incomplete")
	}
	return cursor, nil
}

func (h *Handler) listRecords(w http.ResponseWriter, r *http.Request) {
	options, err := parseListOptions(r.URL.Query())
	if err != nil {
		var invalid *invalidQueryError
		if errors.As(err, &invalid) {
			writeError(w, http.StatusBadRequest, invalid.code, invalid.message)
			return
		}
		writeError(w, http.StatusBadRequest, "invalid_query", "query parameters are invalid")
		return
	}
	result, err := h.repository.List(r.Context(), options)
	switch {
	case errors.Is(err, ErrUnavailable):
		writeError(w, http.StatusServiceUnavailable, "storage_unavailable", "record storage is temporarily unavailable")
	case err != nil:
		writeError(w, http.StatusInternalServerError, "internal_error", "unable to list records")
	default:
		response := struct {
			Records    []Record `json:"records"`
			NextCursor string   `json:"next_cursor,omitempty"`
		}{Records: result.Records}
		if response.Records == nil {
			response.Records = []Record{}
		}
		if result.Next != nil {
			response.NextCursor = encodeCursor(*result.Next)
		}
		writeJSON(w, http.StatusOK, response)
	}
}
