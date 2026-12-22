package webhooks

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"

	"github.com/otisjosh/Joseph-Otitigbe/internal/auth"
)

const maxRequestBody = 16 << 10

type Handler struct {
	store    Store
	validate URLValidator
}

func NewHandler(store Store, validate URLValidator) http.Handler {
	if validate == nil {
		validate = ValidatePublicURL
	}
	return &Handler{store: store, validate: validate}
}

func (h *Handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	switch {
	case r.URL.Path == "/webhooks":
		switch r.Method {
		case http.MethodGet:
			h.listEndpoints(w, r)
		case http.MethodPost:
			h.createEndpoint(w, r)
		default:
			methodNotAllowed(w, "GET, POST")
		}
	case strings.HasPrefix(r.URL.Path, "/webhooks/"):
		h.manageEndpoint(w, r)
	default:
		writeError(w, http.StatusNotFound, "not_found", "resource not found")
	}
}

func (h *Handler) listEndpoints(w http.ResponseWriter, r *http.Request) {
	endpoints, err := h.store.ListEndpoints(r.Context())
	if err != nil {
		writeStoreError(w, err)
		return
	}
	if endpoints == nil {
		endpoints = []Endpoint{}
	}
	writeJSON(w, http.StatusOK, struct {
		Webhooks []Endpoint `json:"webhooks"`
	}{Webhooks: endpoints})
}

func (h *Handler) createEndpoint(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, maxRequestBody)
	decoder := json.NewDecoder(r.Body)
	decoder.DisallowUnknownFields()
	var input struct {
		Name       string   `json:"name"`
		URL        string   `json:"url"`
		EventTypes []string `json:"event_types"`
	}
	if err := decoder.Decode(&input); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_json", "request body must contain a valid webhook endpoint")
		return
	}
	var extra any
	if err := decoder.Decode(&extra); err != io.EOF {
		writeError(w, http.StatusBadRequest, "invalid_json", "request must contain exactly one JSON object")
		return
	}

	name, target, eventTypes, err := ValidateEndpointInput(input.Name, input.URL, input.EventTypes)
	switch {
	case errors.Is(err, ErrInvalidEventType):
		writeError(w, http.StatusBadRequest, "invalid_event_type", "event_types must contain supported event types")
		return
	case err != nil:
		writeError(w, http.StatusBadRequest, "invalid_webhook", "name, URL, and event types are required")
		return
	}
	if err := h.validate(r.Context(), target); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_webhook_url", "webhook URL must target a public HTTP or HTTPS address")
		return
	}
	principal, ok := auth.PrincipalFromContext(r.Context())
	if !ok {
		writeError(w, http.StatusUnauthorized, "authentication_required", "an administrator API key is required")
		return
	}
	secret, err := GenerateSecret()
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal_error", "unable to create webhook endpoint")
		return
	}
	actorID := principal.KeyID
	endpoint, err := h.store.CreateEndpoint(r.Context(), Endpoint{
		Name:           name,
		URL:            target.String(),
		EventTypes:     eventTypes,
		Active:         true,
		CreatedByKeyID: &actorID,
	}, secret)
	if err != nil {
		writeStoreError(w, err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Pragma", "no-cache")
	writeJSON(w, http.StatusCreated, EndpointWithSecret{Endpoint: endpoint, Secret: secret})
}

func (h *Handler) manageEndpoint(w http.ResponseWriter, r *http.Request) {
	parts := strings.Split(strings.TrimPrefix(r.URL.Path, "/webhooks/"), "/")
	if len(parts) == 0 || parts[0] == "" {
		writeError(w, http.StatusBadRequest, "invalid_webhook_id", "webhook ID must be a positive integer")
		return
	}
	id, err := parseWebhookID(parts[0])
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid_webhook_id", "webhook ID must be a positive integer")
		return
	}

	switch {
	case len(parts) == 1 && r.Method == http.MethodGet:
		h.getEndpoint(w, r, id)
	case len(parts) == 1 && r.Method == http.MethodPatch:
		h.updateEndpoint(w, r, id)
	case len(parts) == 1 && r.Method == http.MethodDelete:
		h.deleteEndpoint(w, r, id)
	case len(parts) == 2 && parts[1] == "deliveries" && r.Method == http.MethodGet:
		h.listDeliveries(w, r, id)
	case len(parts) == 2 && parts[1] == "rotate-secret" && r.Method == http.MethodPost:
		h.rotateSecret(w, r, id)
	case len(parts) == 4 && parts[1] == "deliveries" && parts[3] == "replay":
		deliveryID, err := parseWebhookID(parts[2])
		if err != nil {
			writeError(w, http.StatusBadRequest, "invalid_delivery_id", "delivery ID must be a positive integer")
			return
		}
		if r.Method != http.MethodPost {
			methodNotAllowed(w, http.MethodPost)
			return
		}
		h.replayDelivery(w, r, id, deliveryID)
	case len(parts) == 1:
		methodNotAllowed(w, "GET, PATCH, DELETE")
	case len(parts) == 2 && parts[1] == "deliveries":
		methodNotAllowed(w, http.MethodGet)
	case len(parts) == 2 && parts[1] == "rotate-secret":
		methodNotAllowed(w, http.MethodPost)
	default:
		writeError(w, http.StatusNotFound, "not_found", "resource not found")
	}
}

func (h *Handler) getEndpoint(w http.ResponseWriter, r *http.Request, id int64) {
	endpoint, err := h.store.GetEndpoint(r.Context(), id)
	if err != nil {
		writeStoreError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, endpoint)
}

func (h *Handler) updateEndpoint(w http.ResponseWriter, r *http.Request, id int64) {
	r.Body = http.MaxBytesReader(w, r.Body, maxRequestBody)
	decoder := json.NewDecoder(r.Body)
	decoder.DisallowUnknownFields()
	var input struct {
		Name       *string   `json:"name"`
		URL        *string   `json:"url"`
		EventTypes *[]string `json:"event_types"`
		Active     *bool     `json:"active"`
	}
	if err := decoder.Decode(&input); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_json", "request body must contain at least one webhook endpoint field")
		return
	}
	var extra any
	if err := decoder.Decode(&extra); err != io.EOF {
		writeError(w, http.StatusBadRequest, "invalid_json", "request must contain exactly one JSON object")
		return
	}

	update := EndpointUpdate{Name: input.Name, URL: input.URL, Active: input.Active}
	if input.EventTypes != nil {
		update.EventTypes = *input.EventTypes
	}
	validated, target, err := ValidateEndpointUpdate(update)
	switch {
	case errors.Is(err, ErrInvalidEventType):
		writeError(w, http.StatusBadRequest, "invalid_event_type", "event_types must contain supported event types")
		return
	case err != nil:
		writeError(w, http.StatusBadRequest, "invalid_webhook", "name, URL, event types, or active status is invalid")
		return
	}
	if target != nil {
		if err := h.validate(r.Context(), target); err != nil {
			writeError(w, http.StatusBadRequest, "invalid_webhook_url", "webhook URL must target a public HTTP or HTTPS address")
			return
		}
	}

	principal, ok := auth.PrincipalFromContext(r.Context())
	if !ok {
		writeError(w, http.StatusUnauthorized, "authentication_required", "an administrator API key is required")
		return
	}
	actorID := principal.KeyID
	endpoint, err := h.store.UpdateEndpoint(r.Context(), id, validated, &actorID)
	if err != nil {
		writeStoreError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, endpoint)
}

func (h *Handler) rotateSecret(w http.ResponseWriter, r *http.Request, id int64) {
	principal, ok := auth.PrincipalFromContext(r.Context())
	if !ok {
		writeError(w, http.StatusUnauthorized, "authentication_required", "an administrator API key is required")
		return
	}
	secret, err := GenerateSecret()
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal_error", "unable to rotate webhook secret")
		return
	}
	actorID := principal.KeyID
	endpoint, err := h.store.RotateEndpointSecret(r.Context(), id, secret, &actorID)
	switch {
	case errors.Is(err, ErrNotFound):
		writeError(w, http.StatusNotFound, "webhook_not_found", "webhook endpoint not found")
	case errors.Is(err, ErrEndpointInactive):
		writeError(w, http.StatusConflict, "webhook_inactive", "webhook endpoint is inactive")
	case err != nil:
		writeStoreError(w, err)
	default:
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Pragma", "no-cache")
		writeJSON(w, http.StatusOK, EndpointWithSecret{Endpoint: endpoint, Secret: secret})
	}
}

func (h *Handler) deleteEndpoint(w http.ResponseWriter, r *http.Request, id int64) {
	principal, ok := auth.PrincipalFromContext(r.Context())
	if !ok {
		writeError(w, http.StatusUnauthorized, "authentication_required", "an administrator API key is required")
		return
	}
	actorID := principal.KeyID
	endpoint, err := h.store.DeleteEndpoint(r.Context(), id, &actorID)
	if err != nil {
		writeStoreError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, endpoint)
}

func (h *Handler) listDeliveries(w http.ResponseWriter, r *http.Request, id int64) {
	values := r.URL.Query()
	for key, entries := range values {
		if key != "limit" {
			writeError(w, http.StatusBadRequest, "invalid_query", "unknown query parameter")
			return
		}
		if len(entries) != 1 {
			writeError(w, http.StatusBadRequest, "invalid_query", "limit may only be specified once")
			return
		}
	}
	limit := DefaultDeliveryLimit
	if raw := values.Get("limit"); raw != "" {
		parsed, err := strconv.Atoi(raw)
		if err != nil || parsed < 1 || parsed > MaxDeliveryLimit {
			writeError(w, http.StatusBadRequest, "invalid_limit", "limit must be between 1 and 200")
			return
		}
		limit = parsed
	}
	deliveries, err := h.store.ListDeliveries(r.Context(), id, limit)
	if err != nil {
		writeStoreError(w, err)
		return
	}
	if deliveries == nil {
		deliveries = []Delivery{}
	}
	writeJSON(w, http.StatusOK, struct {
		Deliveries []Delivery `json:"deliveries"`
	}{Deliveries: deliveries})
}

func (h *Handler) replayDelivery(w http.ResponseWriter, r *http.Request, endpointID, deliveryID int64) {
	delivery, err := h.store.ReplayDelivery(r.Context(), endpointID, deliveryID)
	switch {
	case errors.Is(err, ErrNotFound):
		writeError(w, http.StatusNotFound, "webhook_not_found", "webhook endpoint not found")
	case errors.Is(err, ErrDeliveryNotFound):
		writeError(w, http.StatusNotFound, "delivery_not_found", "webhook delivery not found")
	case errors.Is(err, ErrDeliveryNotReplayable):
		writeError(w, http.StatusConflict, "delivery_not_replayable", "only failed or succeeded deliveries can be replayed")
	case errors.Is(err, ErrEndpointInactive):
		writeError(w, http.StatusConflict, "webhook_inactive", "webhook endpoint is inactive")
	case err != nil:
		writeStoreError(w, err)
	default:
		writeJSON(w, http.StatusAccepted, delivery)
	}
}

func parseWebhookID(raw string) (int64, error) {
	id, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || id < 1 || strconv.FormatInt(id, 10) != raw {
		return 0, errors.New("invalid webhook ID")
	}
	return id, nil
}

func writeStoreError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, ErrUnavailable):
		writeError(w, http.StatusServiceUnavailable, "storage_unavailable", "webhook storage is temporarily unavailable")
	case errors.Is(err, ErrNotFound):
		writeError(w, http.StatusNotFound, "webhook_not_found", "webhook endpoint not found")
	default:
		writeError(w, http.StatusInternalServerError, "internal_error", "unable to process webhook request")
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
