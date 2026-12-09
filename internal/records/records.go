package records

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/mail"
	"strconv"
	"strings"
	"sync"
	"time"
)

const maxRequestBody = 1 << 20

var (
	ErrInvalidRecord = errors.New("name and a valid email are required")
	ErrDuplicate     = errors.New("a record with this email already exists")
	ErrNotFound      = errors.New("record not found")
	ErrUnavailable   = errors.New("record storage unavailable")
)

type Record struct {
	ID        int64     `json:"id"`
	Name      string    `json:"name"`
	Email     string    `json:"email"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
}

type UpdateInput struct {
	Name  *string `json:"name"`
	Email *string `json:"email"`
}

type Repository interface {
	Create(ctx context.Context, name, email string) (Record, error)
	Get(ctx context.Context, id int64) (Record, error)
	List(ctx context.Context, options ListOptions) (ListResult, error)
	Update(ctx context.Context, id int64, input UpdateInput) (Record, error)
	Delete(ctx context.Context, id int64) (Record, error)
}

type Store struct {
	mu      sync.RWMutex
	nextID  int64
	records map[int64]Record
	emails  map[string]int64
	now     func() time.Time
}

func NewStore() *Store {
	return &Store{nextID: 1, records: make(map[int64]Record), emails: make(map[string]int64), now: time.Now}
}

func normalizeEmail(email string) string {
	return strings.ToLower(strings.TrimSpace(email))
}

func validEmail(email string) bool {
	if len(email) > 254 {
		return false
	}
	address, err := mail.ParseAddress(email)
	if err != nil || address.Address != email {
		return false
	}
	at := strings.LastIndexByte(email, '@')
	if at <= 0 || at == len(email)-1 {
		return false
	}
	domain := email[at+1:]
	if !strings.Contains(domain, ".") || strings.HasPrefix(domain, ".") || strings.HasSuffix(domain, ".") {
		return false
	}
	for _, label := range strings.Split(domain, ".") {
		if label == "" || label[0] == '-' || label[len(label)-1] == '-' {
			return false
		}
		for _, r := range label {
			if !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '-') {
				return false
			}
		}
	}
	return true
}

func ValidateRecord(name, email string) (string, string, error) {
	name = strings.TrimSpace(name)
	email = strings.TrimSpace(email)
	if name == "" || !validEmail(email) {
		return "", "", ErrInvalidRecord
	}
	return name, email, nil
}

func ValidateUpdate(input UpdateInput) (UpdateInput, error) {
	if input.Name == nil && input.Email == nil {
		return UpdateInput{}, ErrInvalidRecord
	}
	if input.Name != nil {
		name := strings.TrimSpace(*input.Name)
		if name == "" {
			return UpdateInput{}, ErrInvalidRecord
		}
		input.Name = &name
	}
	if input.Email != nil {
		email := strings.TrimSpace(*input.Email)
		if !validEmail(email) {
			return UpdateInput{}, ErrInvalidRecord
		}
		input.Email = &email
	}
	return input, nil
}

func (s *Store) Create(ctx context.Context, name, email string) (Record, error) {
	if err := ctx.Err(); err != nil {
		return Record{}, err
	}
	name, email, err := ValidateRecord(name, email)
	if err != nil {
		return Record{}, err
	}

	key := normalizeEmail(email)
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return Record{}, err
	}
	if _, exists := s.emails[key]; exists {
		return Record{}, ErrDuplicate
	}
	now := s.now().UTC()
	record := Record{ID: s.nextID, Name: name, Email: email, CreatedAt: now, UpdatedAt: now}
	s.nextID++
	s.records[record.ID] = record
	s.emails[key] = record.ID
	return record, nil
}

func (s *Store) Get(ctx context.Context, id int64) (Record, error) {
	if err := ctx.Err(); err != nil {
		return Record{}, err
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	record, ok := s.records[id]
	if !ok {
		return Record{}, ErrNotFound
	}
	return record, nil
}

func (s *Store) Update(ctx context.Context, id int64, input UpdateInput) (Record, error) {
	if err := ctx.Err(); err != nil {
		return Record{}, err
	}
	input, err := ValidateUpdate(input)
	if err != nil {
		return Record{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return Record{}, err
	}
	record, ok := s.records[id]
	if !ok {
		return Record{}, ErrNotFound
	}
	if input.Email != nil {
		key := normalizeEmail(*input.Email)
		if existing, exists := s.emails[key]; exists && existing != id {
			return Record{}, ErrDuplicate
		}
		delete(s.emails, normalizeEmail(record.Email))
		s.emails[key] = id
		record.Email = *input.Email
	}
	if input.Name != nil {
		record.Name = *input.Name
	}
	record.UpdatedAt = s.now().UTC()
	s.records[id] = record
	return record, nil
}

func (s *Store) Delete(ctx context.Context, id int64) (Record, error) {
	if err := ctx.Err(); err != nil {
		return Record{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return Record{}, err
	}
	record, ok := s.records[id]
	if !ok {
		return Record{}, ErrNotFound
	}
	delete(s.records, id)
	delete(s.emails, normalizeEmail(record.Email))
	return record, nil
}

type Handler struct {
	repository Repository
}

func NewHandler(repository Repository) http.Handler {
	return &Handler{repository: repository}
}

func (h *Handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	switch {
	case r.URL.Path == "/healthz":
		if r.Method != http.MethodGet {
			methodNotAllowed(w, http.MethodGet)
			return
		}
		w.WriteHeader(http.StatusOK)
	case r.URL.Path == "/records":
		switch r.Method {
		case http.MethodGet:
			h.listRecords(w, r)
		case http.MethodPost:
			h.createRecord(w, r)
		default:
			methodNotAllowed(w, "GET, POST")
		}
	case strings.HasPrefix(r.URL.Path, "/records/"):
		h.manageRecord(w, r)
	default:
		writeError(w, http.StatusNotFound, "not_found", "resource not found")
	}
}

func methodNotAllowed(w http.ResponseWriter, allowed string) {
	w.Header().Set("Allow", allowed)
	writeError(w, http.StatusMethodNotAllowed, "method_not_allowed", "method not allowed")
}

func writeError(w http.ResponseWriter, status int, code, message string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(struct {
		Error struct {
			Code    string `json:"code"`
			Message string `json:"message"`
		} `json:"error"`
	}{Error: struct {
		Code    string `json:"code"`
		Message string `json:"message"`
	}{Code: code, Message: message}})
}

func writeJSON(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(value)
}

func (h *Handler) createRecord(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, maxRequestBody)
	decoder := json.NewDecoder(r.Body)
	decoder.DisallowUnknownFields()
	var input struct {
		Name  string `json:"name"`
		Email string `json:"email"`
	}
	if err := decoder.Decode(&input); err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			writeError(w, http.StatusRequestEntityTooLarge, "request_too_large", "request body exceeds the 1 MiB limit")
		} else {
			writeError(w, http.StatusBadRequest, "invalid_json", "request body must be a valid record object")
		}
		return
	}
	var extra any
	if err := decoder.Decode(&extra); err != io.EOF {
		writeError(w, http.StatusBadRequest, "invalid_json", "request must contain exactly one JSON object")
		return
	}

	name, email, err := ValidateRecord(input.Name, input.Email)
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid_record", err.Error())
		return
	}
	record, err := h.repository.Create(r.Context(), name, email)
	switch {
	case errors.Is(err, ErrDuplicate):
		writeError(w, http.StatusConflict, "duplicate_record", err.Error())
	case errors.Is(err, ErrUnavailable):
		writeError(w, http.StatusServiceUnavailable, "storage_unavailable", "record storage is temporarily unavailable")
	case err != nil:
		writeError(w, http.StatusInternalServerError, "internal_error", "unable to create record")
	default:
		writeJSON(w, http.StatusCreated, record)
	}
}

func (h *Handler) manageRecord(w http.ResponseWriter, r *http.Request) {
	id, err := parseRecordID(strings.TrimPrefix(r.URL.Path, "/records/"))
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid_record_id", "record ID must be a positive integer")
		return
	}
	switch r.Method {
	case http.MethodGet:
		h.getRecord(w, r, id)
	case http.MethodPatch:
		h.updateRecord(w, r, id)
	case http.MethodDelete:
		h.deleteRecord(w, r, id)
	default:
		methodNotAllowed(w, "GET, PATCH, DELETE")
	}
}

func parseRecordID(raw string) (int64, error) {
	id, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || id < 1 || strconv.FormatInt(id, 10) != raw {
		return 0, ErrInvalidRecord
	}
	return id, nil
}

func (h *Handler) getRecord(w http.ResponseWriter, r *http.Request, id int64) {
	record, err := h.repository.Get(r.Context(), id)
	switch {
	case errors.Is(err, ErrNotFound):
		writeError(w, http.StatusNotFound, "not_found", "record not found")
	case errors.Is(err, ErrUnavailable):
		writeError(w, http.StatusServiceUnavailable, "storage_unavailable", "record storage is temporarily unavailable")
	case err != nil:
		writeError(w, http.StatusInternalServerError, "internal_error", "unable to retrieve record")
	default:
		writeJSON(w, http.StatusOK, record)
	}
}

func (h *Handler) updateRecord(w http.ResponseWriter, r *http.Request, id int64) {
	r.Body = http.MaxBytesReader(w, r.Body, maxRequestBody)
	decoder := json.NewDecoder(r.Body)
	decoder.DisallowUnknownFields()
	var input UpdateInput
	if err := decoder.Decode(&input); err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			writeError(w, http.StatusRequestEntityTooLarge, "request_too_large", "request body exceeds the 1 MiB limit")
		} else {
			writeError(w, http.StatusBadRequest, "invalid_json", "request body must contain a valid record update")
		}
		return
	}
	var extra any
	if err := decoder.Decode(&extra); err != io.EOF {
		writeError(w, http.StatusBadRequest, "invalid_json", "request must contain exactly one JSON object")
		return
	}
	input, err := ValidateUpdate(input)
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid_record", err.Error())
		return
	}
	record, err := h.repository.Update(r.Context(), id, input)
	switch {
	case errors.Is(err, ErrNotFound):
		writeError(w, http.StatusNotFound, "not_found", "record not found")
	case errors.Is(err, ErrDuplicate):
		writeError(w, http.StatusConflict, "duplicate_record", err.Error())
	case errors.Is(err, ErrInvalidRecord):
		writeError(w, http.StatusBadRequest, "invalid_record", err.Error())
	case errors.Is(err, ErrUnavailable):
		writeError(w, http.StatusServiceUnavailable, "storage_unavailable", "record storage is temporarily unavailable")
	case err != nil:
		writeError(w, http.StatusInternalServerError, "internal_error", "unable to update record")
	default:
		writeJSON(w, http.StatusOK, record)
	}
}

func (h *Handler) deleteRecord(w http.ResponseWriter, r *http.Request, id int64) {
	_, err := h.repository.Delete(r.Context(), id)
	switch {
	case errors.Is(err, ErrNotFound):
		writeError(w, http.StatusNotFound, "not_found", "record not found")
	case errors.Is(err, ErrUnavailable):
		writeError(w, http.StatusServiceUnavailable, "storage_unavailable", "record storage is temporarily unavailable")
	case err != nil:
		writeError(w, http.StatusInternalServerError, "internal_error", "unable to delete record")
	default:
		w.WriteHeader(http.StatusNoContent)
	}
}
