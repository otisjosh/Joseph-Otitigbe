package audit

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

const (
	DefaultPageSize = 100
	MaxPageSize     = 500

	ActionAuthenticationAttempt = "authentication.attempt"
	ResourceTypeRecord          = "record"
	ResourceTypeAPIKey          = "api_key"
	ResourceTypeAuthentication  = "authentication"
	ResourceTypeWebhookEndpoint = "webhook_endpoint"
	OutcomeSuccess              = "success"
	OutcomeFailure              = "failure"
)

type Event struct {
	ID           int64             `json:"id"`
	OccurredAt   time.Time         `json:"occurred_at"`
	ActorKeyID   *int64            `json:"actor_key_id,omitempty"`
	Action       string            `json:"action"`
	ResourceType string            `json:"resource_type"`
	ResourceID   *int64            `json:"resource_id,omitempty"`
	Details      map[string]string `json:"details"`
	RequestID    string            `json:"request_id,omitempty"`
	Outcome      string            `json:"outcome,omitempty"`
}

type ListOptions struct {
	Limit        int
	BeforeID     int64
	Action       string
	ResourceType string
	ActorKeyID   *int64
	Outcome      string
	Since        *time.Time
	Until        *time.Time
}

type Store interface {
	ListEvents(context.Context, ListOptions) ([]Event, error)
}

type validationError struct {
	code    string
	message string
}

func (e *validationError) Error() string { return e.message }

var allowedQueryParameters = map[string]struct{}{
	"limit":         {},
	"before_id":     {},
	"action":        {},
	"resource_type": {},
	"actor_key_id":  {},
	"outcome":       {},
	"since":         {},
	"until":         {},
}

var supportedResourceTypes = map[string]struct{}{
	ResourceTypeRecord:          {},
	ResourceTypeAPIKey:          {},
	ResourceTypeAuthentication:  {},
	ResourceTypeWebhookEndpoint: {},
}

type Handler struct{ store Store }

func NewHandler(store Store) http.Handler { return &Handler{store: store} }

func (h *Handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		w.Header().Set("Allow", http.MethodGet)
		writeError(w, http.StatusMethodNotAllowed, "method_not_allowed", "method not allowed")
		return
	}
	options, err := parseListOptions(r.URL.Query())
	if err != nil {
		var invalid *validationError
		if errors.As(err, &invalid) {
			writeError(w, http.StatusBadRequest, invalid.code, invalid.message)
			return
		}
		writeError(w, http.StatusBadRequest, "invalid_query", "invalid query parameters")
		return
	}
	events, err := h.store.ListEvents(r.Context(), options)
	if err != nil {
		writeError(w, http.StatusServiceUnavailable, "audit_unavailable", "audit log is temporarily unavailable")
		return
	}
	writeJSON(w, http.StatusOK, struct {
		Events []Event `json:"events"`
	}{Events: events})
}

func parseListOptions(values url.Values) (ListOptions, error) {
	for key, entries := range values {
		if _, ok := allowedQueryParameters[key]; !ok {
			return ListOptions{}, &validationError{code: "invalid_query", message: "unknown query parameter"}
		}
		if len(entries) != 1 {
			return ListOptions{}, &validationError{code: "invalid_query", message: "query parameters may only be specified once"}
		}
	}
	options := ListOptions{Limit: DefaultPageSize}
	if values.Has("limit") {
		value, err := strconv.Atoi(values.Get("limit"))
		if err != nil || value < 1 || value > MaxPageSize {
			return ListOptions{}, &validationError{code: "invalid_limit", message: "limit must be between 1 and 500"}
		}
		options.Limit = value
	}
	if values.Has("before_id") {
		value, err := parsePositiveID(values.Get("before_id"))
		if err != nil {
			return ListOptions{}, &validationError{code: "invalid_before_id", message: "before_id must be a positive integer"}
		}
		options.BeforeID = value
	}
	if values.Has("action") {
		action := strings.TrimSpace(values.Get("action"))
		if action == "" || len(action) > 100 {
			return ListOptions{}, &validationError{code: "invalid_action", message: "action must be between 1 and 100 characters"}
		}
		options.Action = action
	}
	if values.Has("resource_type") {
		resourceType := values.Get("resource_type")
		if _, ok := supportedResourceTypes[resourceType]; !ok {
			return ListOptions{}, &validationError{code: "invalid_resource_type", message: "resource_type is not supported"}
		}
		options.ResourceType = resourceType
	}
	if values.Has("actor_key_id") {
		value, err := parsePositiveID(values.Get("actor_key_id"))
		if err != nil {
			return ListOptions{}, &validationError{code: "invalid_actor_key_id", message: "actor_key_id must be a positive integer"}
		}
		options.ActorKeyID = &value
	}
	if values.Has("outcome") {
		outcome := values.Get("outcome")
		if outcome != OutcomeSuccess && outcome != OutcomeFailure {
			return ListOptions{}, &validationError{code: "invalid_outcome", message: "outcome must be success or failure"}
		}
		options.Outcome = outcome
	}
	if values.Has("since") {
		value, err := time.Parse(time.RFC3339Nano, values.Get("since"))
		if err != nil {
			return ListOptions{}, &validationError{code: "invalid_since", message: "since must be an RFC 3339 timestamp"}
		}
		value = value.UTC()
		options.Since = &value
	}
	if values.Has("until") {
		value, err := time.Parse(time.RFC3339Nano, values.Get("until"))
		if err != nil {
			return ListOptions{}, &validationError{code: "invalid_until", message: "until must be an RFC 3339 timestamp"}
		}
		value = value.UTC()
		options.Until = &value
	}
	if options.Since != nil && options.Until != nil && options.Since.After(*options.Until) {
		return ListOptions{}, &validationError{code: "invalid_time_range", message: "since must not be after until"}
	}
	return options, nil
}

func parsePositiveID(raw string) (int64, error) {
	value, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || value < 1 || strconv.FormatInt(value, 10) != raw {
		return 0, errors.New("invalid positive integer")
	}
	return value, nil
}

func writeError(w http.ResponseWriter, status int, code, message string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]any{"error": map[string]string{"code": code, "message": message}})
}
func writeJSON(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(value)
}
