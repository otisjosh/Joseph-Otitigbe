package records

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/mail"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/otisjosh/Joseph-Otitigbe/internal/auth"
)

const (
	maxRequestBody = 1 << 20
	MaxBulkRecords = 100

	IdempotencyHeader         = "Idempotency-Key"
	MaxIdempotencyKeyLength   = 255
	IdempotencyRetention      = 24 * time.Hour
	OperationRecordCreate     = "record.create"
	OperationRecordBulkCreate = "record.bulk_create"
)

var (
	ErrInvalidRecord         = errors.New("name and a valid email are required")
	ErrDuplicate             = errors.New("a record with this email already exists")
	ErrNotFound              = errors.New("record not found")
	ErrUnavailable           = errors.New("record storage unavailable")
	ErrIdempotencyConflict   = errors.New("idempotency key was already used with a different request payload")
	ErrIdempotencyInProgress = errors.New("an idempotent request with this key is still in progress")
	ErrInvalidIdempotencyKey = errors.New("idempotency key must contain 1 to 255 visible ASCII characters")
)

type IdempotencyKey struct {
	ActorKeyID int64
	Operation  string
	Key        string
}

type IdempotentResult struct {
	Status   int
	Body     []byte
	Replayed bool
}

type Record struct {
	ID        int64     `json:"id"`
	Name      string    `json:"name"`
	Email     string    `json:"email"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
}

type RecordInput struct {
	Name  string `json:"name"`
	Email string `json:"email"`
}

type UpdateInput struct {
	Name  *string `json:"name"`
	Email *string `json:"email"`
}

type Repository interface {
	Create(ctx context.Context, name, email string) (Record, error)
	BulkCreate(ctx context.Context, inputs []RecordInput) ([]Record, error)
	CreateWithIdempotency(ctx context.Context, name, email string, key IdempotencyKey) (IdempotentResult, error)
	BulkCreateWithIdempotency(ctx context.Context, inputs []RecordInput, key IdempotencyKey) (IdempotentResult, error)
	Get(ctx context.Context, id int64) (Record, error)
	List(ctx context.Context, options ListOptions) (ListResult, error)
	Update(ctx context.Context, id int64, input UpdateInput) (Record, error)
	Delete(ctx context.Context, id int64) (Record, error)
}

type Store struct {
	mu          sync.RWMutex
	nextID      int64
	records     map[int64]Record
	emails      map[string]int64
	idempotency map[string]idempotencyEntry
	now         func() time.Time
}

type idempotencyEntry struct {
	fingerprint [32]byte
	status      int
	body        []byte
	expiresAt   time.Time
}

func NewStore() *Store {
	return &Store{
		nextID:      1,
		records:     make(map[int64]Record),
		emails:      make(map[string]int64),
		idempotency: make(map[string]idempotencyEntry),
		now:         time.Now,
	}
}

func ValidateIdempotencyKey(key string) error {
	if key == "" || len(key) > MaxIdempotencyKeyLength {
		return ErrInvalidIdempotencyKey
	}
	for i := 0; i < len(key); i++ {
		if key[i] < 0x21 || key[i] > 0x7e {
			return ErrInvalidIdempotencyKey
		}
	}
	return nil
}

func IdempotencyFingerprint(operation string, inputs []RecordInput) [32]byte {
	payload := struct {
		Operation string        `json:"operation"`
		Records   []RecordInput `json:"records"`
	}{Operation: operation, Records: inputs}
	encoded, _ := json.Marshal(payload)
	return sha256.Sum256(encoded)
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
	created, err := s.BulkCreate(ctx, []RecordInput{{Name: name, Email: email}})
	if err != nil {
		return Record{}, err
	}
	return created[0], nil
}

func (s *Store) BulkCreate(ctx context.Context, inputs []RecordInput) ([]Record, error) {
	normalized, seen, err := validateBulkInputs(inputs)
	if err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return s.bulkCreateLocked(normalized, seen)
}

func (s *Store) CreateWithIdempotency(ctx context.Context, name, email string, key IdempotencyKey) (IdempotentResult, error) {
	return s.createWithIdempotency(ctx, []RecordInput{{Name: name, Email: email}}, key, true)
}

func (s *Store) BulkCreateWithIdempotency(ctx context.Context, inputs []RecordInput, key IdempotencyKey) (IdempotentResult, error) {
	return s.createWithIdempotency(ctx, inputs, key, false)
}

func (s *Store) createWithIdempotency(ctx context.Context, inputs []RecordInput, key IdempotencyKey, single bool) (IdempotentResult, error) {
	if err := ValidateIdempotencyKey(key.Key); err != nil {
		return IdempotentResult{}, err
	}
	normalized, seen, err := validateBulkInputs(inputs)
	if err != nil {
		return IdempotentResult{}, err
	}
	if err := ctx.Err(); err != nil {
		return IdempotentResult{}, err
	}
	fingerprint := IdempotencyFingerprint(key.Operation, normalized)
	mapKey := idempotencyMapKey(key)

	s.mu.Lock()
	defer s.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return IdempotentResult{}, err
	}
	now := s.now().UTC()
	if entry, ok := s.idempotency[mapKey]; ok {
		if now.Before(entry.expiresAt) {
			if entry.fingerprint != fingerprint {
				return IdempotentResult{}, ErrIdempotencyConflict
			}
			return IdempotentResult{Status: entry.status, Body: entry.body, Replayed: true}, nil
		}
		delete(s.idempotency, mapKey)
	}

	created, err := s.bulkCreateLocked(normalized, seen)
	if err != nil {
		return IdempotentResult{}, err
	}
	body, err := EncodeIdempotentResponse(created, single)
	if err != nil {
		return IdempotentResult{}, err
	}
	s.idempotency[mapKey] = idempotencyEntry{
		fingerprint: fingerprint,
		status:      http.StatusCreated,
		body:        body,
		expiresAt:   now.Add(IdempotencyRetention),
	}
	return IdempotentResult{Status: http.StatusCreated, Body: body}, nil
}

func validateBulkInputs(inputs []RecordInput) ([]RecordInput, map[string]struct{}, error) {
	if len(inputs) == 0 || len(inputs) > MaxBulkRecords {
		return nil, nil, ErrInvalidRecord
	}
	normalized := make([]RecordInput, len(inputs))
	seen := make(map[string]struct{}, len(inputs))
	for i, input := range inputs {
		name, email, err := ValidateRecord(input.Name, input.Email)
		if err != nil {
			return nil, nil, err
		}
		key := normalizeEmail(email)
		if _, exists := seen[key]; exists {
			return nil, nil, ErrDuplicate
		}
		seen[key] = struct{}{}
		normalized[i] = RecordInput{Name: name, Email: email}
	}
	return normalized, seen, nil
}

func (s *Store) bulkCreateLocked(normalized []RecordInput, seen map[string]struct{}) ([]Record, error) {
	for key := range seen {
		if _, exists := s.emails[key]; exists {
			return nil, ErrDuplicate
		}
	}
	now := s.now().UTC()
	created := make([]Record, 0, len(normalized))
	for _, input := range normalized {
		record := Record{ID: s.nextID, Name: input.Name, Email: input.Email, CreatedAt: now, UpdatedAt: now}
		s.nextID++
		s.records[record.ID] = record
		s.emails[normalizeEmail(record.Email)] = record.ID
		created = append(created, record)
	}
	return created, nil
}

func idempotencyMapKey(key IdempotencyKey) string {
	return fmt.Sprintf("%d\x00%s\x00%s", key.ActorKeyID, key.Operation, key.Key)
}

func EncodeIdempotentResponse(created []Record, single bool) ([]byte, error) {
	if single {
		if len(created) != 1 {
			return nil, ErrInvalidRecord
		}
		return json.Marshal(created[0])
	}
	return json.Marshal(struct {
		Records []Record `json:"records"`
	}{Records: created})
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
	case r.URL.Path == "/records/bulk":
		if r.Method != http.MethodPost {
			methodNotAllowed(w, http.MethodPost)
			return
		}
		h.bulkCreateRecords(w, r)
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
	idempotencyKey, err := requestIdempotencyKey(r)
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid_idempotency_key", err.Error())
		return
	}
	var scope IdempotencyKey
	if idempotencyKey != "" {
		var ok bool
		scope, ok = h.idempotencyScope(w, r, idempotencyKey, OperationRecordCreate)
		if !ok {
			return
		}
	}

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
	if idempotencyKey != "" {
		result, err := h.repository.CreateWithIdempotency(r.Context(), name, email, scope)
		writeIdempotentResult(w, result, err)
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

func (h *Handler) bulkCreateRecords(w http.ResponseWriter, r *http.Request) {
	idempotencyKey, err := requestIdempotencyKey(r)
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid_idempotency_key", err.Error())
		return
	}
	var scope IdempotencyKey
	if idempotencyKey != "" {
		var ok bool
		scope, ok = h.idempotencyScope(w, r, idempotencyKey, OperationRecordBulkCreate)
		if !ok {
			return
		}
	}

	r.Body = http.MaxBytesReader(w, r.Body, maxRequestBody)
	decoder := json.NewDecoder(r.Body)
	decoder.DisallowUnknownFields()
	var input struct {
		Records []RecordInput `json:"records"`
	}
	if err := decoder.Decode(&input); err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			writeError(w, http.StatusRequestEntityTooLarge, "request_too_large", "request body exceeds the 1 MiB limit")
		} else {
			writeError(w, http.StatusBadRequest, "invalid_json", "request body must contain a records array")
		}
		return
	}
	var extra any
	if err := decoder.Decode(&extra); err != io.EOF {
		writeError(w, http.StatusBadRequest, "invalid_json", "request must contain exactly one JSON object")
		return
	}
	if len(input.Records) == 0 || len(input.Records) > MaxBulkRecords {
		writeError(w, http.StatusBadRequest, "invalid_record", "records must contain between 1 and 100 items")
		return
	}
	for i := range input.Records {
		name, email, err := ValidateRecord(input.Records[i].Name, input.Records[i].Email)
		if err != nil {
			writeError(w, http.StatusBadRequest, "invalid_record", fmt.Sprintf("record %d: %s", i+1, err.Error()))
			return
		}
		input.Records[i] = RecordInput{Name: name, Email: email}
	}
	if idempotencyKey != "" {
		result, err := h.repository.BulkCreateWithIdempotency(r.Context(), input.Records, scope)
		writeIdempotentResult(w, result, err)
		return
	}
	created, err := h.repository.BulkCreate(r.Context(), input.Records)
	switch {
	case errors.Is(err, ErrDuplicate):
		writeError(w, http.StatusConflict, "duplicate_record", err.Error())
	case errors.Is(err, ErrInvalidRecord):
		writeError(w, http.StatusBadRequest, "invalid_record", err.Error())
	case errors.Is(err, ErrUnavailable):
		writeError(w, http.StatusServiceUnavailable, "storage_unavailable", "record storage is temporarily unavailable")
	case err != nil:
		writeError(w, http.StatusInternalServerError, "internal_error", "unable to create records")
	default:
		writeJSON(w, http.StatusCreated, struct {
			Records []Record `json:"records"`
		}{Records: created})
	}
}

func requestIdempotencyKey(r *http.Request) (string, error) {
	values := r.Header.Values(IdempotencyHeader)
	if len(values) == 0 {
		return "", nil
	}
	if len(values) != 1 {
		return "", ErrInvalidIdempotencyKey
	}
	if err := ValidateIdempotencyKey(values[0]); err != nil {
		return "", err
	}
	return values[0], nil
}

func (h *Handler) idempotencyScope(w http.ResponseWriter, r *http.Request, key, operation string) (IdempotencyKey, bool) {
	principal, ok := auth.PrincipalFromContext(r.Context())
	if !ok {
		writeError(w, http.StatusUnauthorized, "authentication_required", "an API key is required")
		return IdempotencyKey{}, false
	}
	return IdempotencyKey{ActorKeyID: principal.KeyID, Operation: operation, Key: key}, true
}

func writeIdempotentResult(w http.ResponseWriter, result IdempotentResult, err error) {
	switch {
	case errors.Is(err, ErrIdempotencyConflict):
		writeError(w, http.StatusConflict, "idempotency_key_reused", ErrIdempotencyConflict.Error())
	case errors.Is(err, ErrIdempotencyInProgress):
		w.Header().Set("Retry-After", "1")
		writeError(w, http.StatusConflict, "idempotency_in_progress", ErrIdempotencyInProgress.Error())
	case errors.Is(err, ErrDuplicate):
		writeError(w, http.StatusConflict, "duplicate_record", err.Error())
	case errors.Is(err, ErrInvalidRecord):
		writeError(w, http.StatusBadRequest, "invalid_record", err.Error())
	case errors.Is(err, ErrInvalidIdempotencyKey):
		writeError(w, http.StatusBadRequest, "invalid_idempotency_key", err.Error())
	case errors.Is(err, ErrUnavailable):
		writeError(w, http.StatusServiceUnavailable, "storage_unavailable", "record storage is temporarily unavailable")
	case err != nil:
		writeError(w, http.StatusInternalServerError, "internal_error", "unable to create records")
	case result.Status < http.StatusOK || result.Status >= http.StatusMultipleChoices || len(result.Body) == 0:
		writeError(w, http.StatusInternalServerError, "internal_error", "unable to create records")
	default:
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(result.Status)
		_, _ = w.Write(result.Body)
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
