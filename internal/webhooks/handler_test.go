package webhooks

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/otisjosh/Joseph-Otitigbe/internal/auth"
)

type handlerStore struct {
	endpoints        []Endpoint
	deliveries       []Delivery
	created          Endpoint
	createdSecret    string
	createErr        error
	listErr          error
	getErr           error
	updateErr        error
	deleteErr        error
	deliveriesErr    error
	replayErr        error
	replayed         Delivery
	replayEndpointID int64
	replayDeliveryID int64
	updatedID        int64
	updatedActor     *int64
	rotatedSecret    string
	rotatedID        int64
	rotatedActor     *int64
	rotateErr        error
}

func (s *handlerStore) CreateEndpoint(_ context.Context, endpoint Endpoint, secret string) (Endpoint, error) {
	if s.createErr != nil {
		return Endpoint{}, s.createErr
	}
	endpoint.ID = 1
	endpoint.CreatedAt = time.Now().UTC()
	endpoint.UpdatedAt = endpoint.CreatedAt
	s.created = endpoint
	s.createdSecret = secret
	s.endpoints = append(s.endpoints, endpoint)
	return endpoint, nil
}
func (s *handlerStore) ListEndpoints(context.Context) ([]Endpoint, error) {
	if s.listErr != nil {
		return nil, s.listErr
	}
	return s.endpoints, nil
}
func (s *handlerStore) GetEndpoint(_ context.Context, id int64) (Endpoint, error) {
	if s.getErr != nil {
		return Endpoint{}, s.getErr
	}
	for _, endpoint := range s.endpoints {
		if endpoint.ID == id {
			return endpoint, nil
		}
	}
	return Endpoint{}, ErrNotFound
}
func (s *handlerStore) UpdateEndpoint(_ context.Context, id int64, update EndpointUpdate, actorID *int64) (Endpoint, error) {
	if s.updateErr != nil {
		return Endpoint{}, s.updateErr
	}
	for i, endpoint := range s.endpoints {
		if endpoint.ID != id {
			continue
		}
		if update.Name != nil {
			endpoint.Name = *update.Name
		}
		if update.URL != nil {
			endpoint.URL = *update.URL
		}
		if update.EventTypes != nil {
			endpoint.EventTypes = append([]string(nil), update.EventTypes...)
		}
		if update.Active != nil {
			endpoint.Active = *update.Active
		}
		endpoint.UpdatedAt = time.Now().UTC()
		s.endpoints[i] = endpoint
		s.updatedID = id
		s.updatedActor = actorID
		return endpoint, nil
	}
	return Endpoint{}, ErrNotFound
}
func (s *handlerStore) RotateEndpointSecret(_ context.Context, id int64, secret string, actorID *int64) (Endpoint, error) {
	if s.rotateErr != nil {
		return Endpoint{}, s.rotateErr
	}
	for i, endpoint := range s.endpoints {
		if endpoint.ID != id {
			continue
		}
		if !endpoint.Active {
			return Endpoint{}, ErrEndpointInactive
		}
		endpoint.UpdatedAt = time.Now().UTC()
		s.endpoints[i] = endpoint
		s.rotatedSecret = secret
		s.rotatedID = id
		s.rotatedActor = actorID
		return endpoint, nil
	}
	return Endpoint{}, ErrNotFound
}
func (s *handlerStore) DeleteEndpoint(_ context.Context, id int64, _ *int64) (Endpoint, error) {
	if s.deleteErr != nil {
		return Endpoint{}, s.deleteErr
	}
	for i, endpoint := range s.endpoints {
		if endpoint.ID == id {
			endpoint.Active = false
			s.endpoints[i] = endpoint
			return endpoint, nil
		}
	}
	return Endpoint{}, ErrNotFound
}
func (s *handlerStore) ListDeliveries(context.Context, int64, int) ([]Delivery, error) {
	if s.deliveriesErr != nil {
		return nil, s.deliveriesErr
	}
	return s.deliveries, nil
}
func (s *handlerStore) ReplayDelivery(_ context.Context, endpointID, deliveryID int64) (Delivery, error) {
	if s.replayErr != nil {
		return Delivery{}, s.replayErr
	}
	s.replayEndpointID = endpointID
	s.replayDeliveryID = deliveryID
	return s.replayed, nil
}
func (s *handlerStore) ClaimDeliveries(context.Context, int, time.Duration) ([]DeliveryJob, error) {
	return nil, nil
}
func (s *handlerStore) CompleteDelivery(context.Context, int64, string) error { return nil }
func (s *handlerStore) FailDelivery(context.Context, int64, string, time.Time, string, bool) error {
	return nil
}

func allowAllURL(context.Context, *url.URL) error { return nil }

func handlerRequest(method, path, body string, withPrincipal bool) *http.Request {
	request := httptest.NewRequest(method, path, strings.NewReader(body))
	if withPrincipal {
		request = request.WithContext(auth.ContextWithPrincipal(request.Context(), auth.Principal{KeyID: 99, Role: auth.RoleAdmin}))
	}
	return request
}

func TestHandlerCreatesListsGetsAndDeletesEndpoints(t *testing.T) {
	store := &handlerStore{deliveries: []Delivery{{ID: 4, EndpointID: 1, EventType: EventRecordCreated, Status: "pending"}}}
	handler := NewHandler(store, allowAllURL)

	create := httptest.NewRecorder()
	handler.ServeHTTP(create, handlerRequest(http.MethodPost, "/webhooks",
		`{"name":"Billing","url":"https://example.com/hooks","event_types":["record.created"]}`, true))
	if create.Code != http.StatusCreated {
		t.Fatalf("create status = %d, body = %s", create.Code, create.Body.String())
	}
	if create.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("Cache-Control = %q, want no-store", create.Header().Get("Cache-Control"))
	}
	var created EndpointWithSecret
	if err := json.Unmarshal(create.Body.Bytes(), &created); err != nil {
		t.Fatalf("decode create response: %v", err)
	}
	if created.ID != 1 || created.Name != "Billing" || created.URL != "https://example.com/hooks" || !created.Active || created.Secret == "" {
		t.Fatalf("created endpoint = %+v, want populated endpoint with a secret", created)
	}
	if store.created.CreatedByKeyID == nil || *store.created.CreatedByKeyID != 99 {
		t.Fatalf("created_by_key_id = %v, want 99", store.created.CreatedByKeyID)
	}
	if store.createdSecret != created.Secret {
		t.Fatalf("stored secret = %q, want response secret", store.createdSecret)
	}

	list := httptest.NewRecorder()
	handler.ServeHTTP(list, handlerRequest(http.MethodGet, "/webhooks", "", true))
	if list.Code != http.StatusOK {
		t.Fatalf("list status = %d, body = %s", list.Code, list.Body.String())
	}
	var listed struct {
		Webhooks []Endpoint `json:"webhooks"`
	}
	if err := json.Unmarshal(list.Body.Bytes(), &listed); err != nil {
		t.Fatalf("decode list response: %v", err)
	}
	if len(listed.Webhooks) != 1 || listed.Webhooks[0].ID != 1 {
		t.Fatalf("listed endpoints = %+v, want endpoint 1", listed.Webhooks)
	}

	get := httptest.NewRecorder()
	handler.ServeHTTP(get, handlerRequest(http.MethodGet, "/webhooks/1", "", true))
	if get.Code != http.StatusOK {
		t.Fatalf("get status = %d, body = %s", get.Code, get.Body.String())
	}

	deliveries := httptest.NewRecorder()
	handler.ServeHTTP(deliveries, handlerRequest(http.MethodGet, "/webhooks/1/deliveries?limit=2", "", true))
	if deliveries.Code != http.StatusOK {
		t.Fatalf("deliveries status = %d, body = %s", deliveries.Code, deliveries.Body.String())
	}
	var listedDeliveries struct {
		Deliveries []Delivery `json:"deliveries"`
	}
	if err := json.Unmarshal(deliveries.Body.Bytes(), &listedDeliveries); err != nil {
		t.Fatalf("decode deliveries response: %v", err)
	}
	if len(listedDeliveries.Deliveries) != 1 || listedDeliveries.Deliveries[0].ID != 4 {
		t.Fatalf("listed deliveries = %+v, want delivery 4", listedDeliveries.Deliveries)
	}

	deleted := httptest.NewRecorder()
	handler.ServeHTTP(deleted, handlerRequest(http.MethodDelete, "/webhooks/1", "", true))
	if deleted.Code != http.StatusOK {
		t.Fatalf("delete status = %d, body = %s", deleted.Code, deleted.Body.String())
	}
	var disabled Endpoint
	if err := json.Unmarshal(deleted.Body.Bytes(), &disabled); err != nil {
		t.Fatalf("decode delete response: %v", err)
	}
	if disabled.Active {
		t.Fatalf("deleted endpoint = %+v, want inactive", disabled)
	}
}

func TestHandlerUpdatesEndpoint(t *testing.T) {
	store := &handlerStore{endpoints: []Endpoint{{
		ID:         1,
		Name:       "Old",
		URL:        "https://old.example/hooks",
		EventTypes: []string{EventRecordCreated},
		Active:     true,
	}}}
	handler := NewHandler(store, allowAllURL)

	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, handlerRequest(http.MethodPatch, "/webhooks/1",
		`{"name":"New","url":"https://new.example/hooks","event_types":["record.updated","record.updated"],"active":false}`, true))
	if recorder.Code != http.StatusOK {
		t.Fatalf("PATCH status = %d, body = %s", recorder.Code, recorder.Body.String())
	}
	var updated Endpoint
	if err := json.Unmarshal(recorder.Body.Bytes(), &updated); err != nil {
		t.Fatalf("decode update response: %v", err)
	}
	if updated.ID != 1 || updated.Name != "New" || updated.URL != "https://new.example/hooks" || updated.Active {
		t.Fatalf("updated endpoint = %+v, want name, URL, and inactive status", updated)
	}
	if len(updated.EventTypes) != 1 || updated.EventTypes[0] != EventRecordUpdated {
		t.Fatalf("updated events = %v, want one record.updated event", updated.EventTypes)
	}
	if updated.UpdatedAt.IsZero() {
		t.Fatal("updated_at is zero")
	}
	if store.updatedID != 1 || store.updatedActor == nil || *store.updatedActor != 99 {
		t.Fatalf("store update id/actor = %d/%v, want 1/99", store.updatedID, store.updatedActor)
	}

	empty := httptest.NewRecorder()
	handler.ServeHTTP(empty, handlerRequest(http.MethodPatch, "/webhooks/1", `{}`, true))
	if empty.Code != http.StatusBadRequest {
		t.Fatalf("empty update status = %d, want 400", empty.Code)
	}
}

func TestHandlerRotatesEndpointSecret(t *testing.T) {
	store := &handlerStore{endpoints: []Endpoint{{
		ID:         1,
		Name:       "Billing",
		URL:        "https://example.com/hooks",
		EventTypes: []string{EventRecordCreated},
		Active:     true,
	}}}
	handler := NewHandler(store, allowAllURL)

	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, handlerRequest(http.MethodPost, "/webhooks/1/rotate-secret", "", true))
	if recorder.Code != http.StatusOK {
		t.Fatalf("rotate status = %d, body = %s", recorder.Code, recorder.Body.String())
	}
	if recorder.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("Cache-Control = %q, want no-store", recorder.Header().Get("Cache-Control"))
	}
	if recorder.Header().Get("Pragma") != "no-cache" {
		t.Fatalf("Pragma = %q, want no-cache", recorder.Header().Get("Pragma"))
	}
	var rotated EndpointWithSecret
	if err := json.Unmarshal(recorder.Body.Bytes(), &rotated); err != nil {
		t.Fatalf("decode rotate response: %v", err)
	}
	if rotated.ID != 1 || len(rotated.Secret) != 43 {
		t.Fatalf("rotated endpoint = %+v, want endpoint 1 with a 43-character secret", rotated)
	}
	if store.rotatedSecret != rotated.Secret || store.rotatedID != 1 {
		t.Fatalf("stored rotation = %q/%d, want response secret for endpoint 1", store.rotatedSecret, store.rotatedID)
	}
	if store.rotatedActor == nil || *store.rotatedActor != 99 {
		t.Fatalf("rotated actor = %v, want 99", store.rotatedActor)
	}
}

func TestHandlerRejectsInvalidSecretRotations(t *testing.T) {
	tests := []struct {
		name       string
		store      *handlerStore
		method     string
		path       string
		principal  bool
		wantStatus int
		wantCode   string
		wantAllow  string
	}{
		{name: "missing principal", store: &handlerStore{}, method: http.MethodPost, path: "/webhooks/1/rotate-secret", wantStatus: http.StatusUnauthorized, wantCode: "authentication_required"},
		{name: "wrong method", store: &handlerStore{}, method: http.MethodGet, path: "/webhooks/1/rotate-secret", principal: true, wantStatus: http.StatusMethodNotAllowed, wantCode: "method_not_allowed", wantAllow: http.MethodPost},
		{name: "invalid id", store: &handlerStore{}, method: http.MethodPost, path: "/webhooks/abc/rotate-secret", principal: true, wantStatus: http.StatusBadRequest, wantCode: "invalid_webhook_id"},
		{name: "missing endpoint", store: &handlerStore{}, method: http.MethodPost, path: "/webhooks/1/rotate-secret", principal: true, wantStatus: http.StatusNotFound, wantCode: "webhook_not_found"},
		{name: "inactive endpoint", store: &handlerStore{endpoints: []Endpoint{{ID: 1, Active: false}}}, method: http.MethodPost, path: "/webhooks/1/rotate-secret", principal: true, wantStatus: http.StatusConflict, wantCode: "webhook_inactive"},
		{name: "storage unavailable", store: &handlerStore{rotateErr: ErrUnavailable}, method: http.MethodPost, path: "/webhooks/1/rotate-secret", principal: true, wantStatus: http.StatusServiceUnavailable, wantCode: "storage_unavailable"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			handler := NewHandler(test.store, allowAllURL)
			recorder := httptest.NewRecorder()
			handler.ServeHTTP(recorder, handlerRequest(test.method, test.path, "", test.principal))
			if recorder.Code != test.wantStatus {
				t.Fatalf("status = %d, body = %s, want %d", recorder.Code, recorder.Body.String(), test.wantStatus)
			}
			var response struct {
				Error struct {
					Code string `json:"code"`
				} `json:"error"`
			}
			if err := json.Unmarshal(recorder.Body.Bytes(), &response); err != nil {
				t.Fatalf("decode error response: %v", err)
			}
			if response.Error.Code != test.wantCode {
				t.Fatalf("error code = %q, want %q", response.Error.Code, test.wantCode)
			}
			if test.wantAllow != "" && recorder.Header().Get("Allow") != test.wantAllow {
				t.Fatalf("Allow = %q, want %q", recorder.Header().Get("Allow"), test.wantAllow)
			}
		})
	}
}

func TestHandlerRejectsInvalidWebhookRequests(t *testing.T) {
	tests := []struct {
		name       string
		method     string
		path       string
		body       string
		principal  bool
		validator  URLValidator
		wantStatus int
		wantCode   string
		wantAllow  string
	}{
		{name: "invalid json", method: http.MethodPost, path: "/webhooks", body: "{", principal: true, validator: allowAllURL, wantStatus: http.StatusBadRequest, wantCode: "invalid_json"},
		{name: "unknown field", method: http.MethodPost, path: "/webhooks", body: `{"name":"Billing","url":"https://example.com","event_types":["record.created"],"extra":1}`, principal: true, validator: allowAllURL, wantStatus: http.StatusBadRequest, wantCode: "invalid_json"},
		{name: "missing name", method: http.MethodPost, path: "/webhooks", body: `{"url":"https://example.com","event_types":["record.created"]}`, principal: true, validator: allowAllURL, wantStatus: http.StatusBadRequest, wantCode: "invalid_webhook"},
		{name: "unsupported event", method: http.MethodPost, path: "/webhooks", body: `{"name":"Billing","url":"https://example.com","event_types":["record.archived"]}`, principal: true, validator: allowAllURL, wantStatus: http.StatusBadRequest, wantCode: "invalid_event_type"},
		{name: "blocked url", method: http.MethodPost, path: "/webhooks", body: `{"name":"Billing","url":"https://example.com","event_types":["record.created"]}`, principal: true, validator: func(context.Context, *url.URL) error { return ErrBlockedDestination }, wantStatus: http.StatusBadRequest, wantCode: "invalid_webhook_url"},
		{name: "missing principal", method: http.MethodPost, path: "/webhooks", body: `{"name":"Billing","url":"https://example.com","event_types":["record.created"]}`, validator: allowAllURL, wantStatus: http.StatusUnauthorized, wantCode: "authentication_required"},
		{name: "invalid id", method: http.MethodGet, path: "/webhooks/abc", principal: true, validator: allowAllURL, wantStatus: http.StatusBadRequest, wantCode: "invalid_webhook_id"},
		{name: "empty update", method: http.MethodPatch, path: "/webhooks/1", body: `{}`, principal: true, validator: allowAllURL, wantStatus: http.StatusBadRequest, wantCode: "invalid_webhook"},
		{name: "update unknown field", method: http.MethodPatch, path: "/webhooks/1", body: `{"name":"Billing","extra":1}`, principal: true, validator: allowAllURL, wantStatus: http.StatusBadRequest, wantCode: "invalid_json"},
		{name: "update invalid event", method: http.MethodPatch, path: "/webhooks/1", body: `{"event_types":["record.archived"]}`, principal: true, validator: allowAllURL, wantStatus: http.StatusBadRequest, wantCode: "invalid_event_type"},
		{name: "update blocked url", method: http.MethodPatch, path: "/webhooks/1", body: `{"url":"https://example.com"}`, principal: true, validator: func(context.Context, *url.URL) error { return ErrBlockedDestination }, wantStatus: http.StatusBadRequest, wantCode: "invalid_webhook_url"},
		{name: "update missing principal", method: http.MethodPatch, path: "/webhooks/1", body: `{"name":"Billing"}`, validator: allowAllURL, wantStatus: http.StatusUnauthorized, wantCode: "authentication_required"},
		{name: "update method not allowed", method: http.MethodPut, path: "/webhooks/1", principal: true, validator: allowAllURL, wantStatus: http.StatusMethodNotAllowed, wantCode: "method_not_allowed", wantAllow: "GET, PATCH, DELETE"},
		{name: "invalid limit", method: http.MethodGet, path: "/webhooks/1/deliveries?limit=0", principal: true, validator: allowAllURL, wantStatus: http.StatusBadRequest, wantCode: "invalid_limit"},
		{name: "unknown query", method: http.MethodGet, path: "/webhooks/1/deliveries?foo=bar", principal: true, validator: allowAllURL, wantStatus: http.StatusBadRequest, wantCode: "invalid_query"},
		{name: "method not allowed", method: http.MethodPut, path: "/webhooks", principal: true, validator: allowAllURL, wantStatus: http.StatusMethodNotAllowed, wantCode: "method_not_allowed", wantAllow: "GET, POST"},
		{name: "malformed path", method: http.MethodGet, path: "/webhooks/1/unknown", principal: true, validator: allowAllURL, wantStatus: http.StatusNotFound, wantCode: "not_found"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			store := &handlerStore{}
			handler := NewHandler(store, test.validator)
			recorder := httptest.NewRecorder()
			handler.ServeHTTP(recorder, handlerRequest(test.method, test.path, test.body, test.principal))
			if recorder.Code != test.wantStatus {
				t.Fatalf("status = %d, body = %s, want %d", recorder.Code, recorder.Body.String(), test.wantStatus)
			}
			var response struct {
				Error struct {
					Code string `json:"code"`
				} `json:"error"`
			}
			if err := json.Unmarshal(recorder.Body.Bytes(), &response); err != nil {
				t.Fatalf("decode error response: %v", err)
			}
			if response.Error.Code != test.wantCode {
				t.Fatalf("error code = %q, want %q", response.Error.Code, test.wantCode)
			}
			if test.wantAllow != "" && recorder.Header().Get("Allow") != test.wantAllow {
				t.Fatalf("Allow = %q, want %q", recorder.Header().Get("Allow"), test.wantAllow)
			}
		})
	}
}

func TestHandlerMapsStoreFailures(t *testing.T) {
	tests := []struct {
		name       string
		store      *handlerStore
		method     string
		path       string
		body       string
		wantStatus int
		wantCode   string
	}{
		{name: "create unavailable", store: &handlerStore{createErr: ErrUnavailable}, method: http.MethodPost, path: "/webhooks", body: `{"name":"Billing","url":"https://example.com","event_types":["record.created"]}`, wantStatus: http.StatusServiceUnavailable, wantCode: "storage_unavailable"},
		{name: "list unavailable", store: &handlerStore{listErr: ErrUnavailable}, method: http.MethodGet, path: "/webhooks", wantStatus: http.StatusServiceUnavailable, wantCode: "storage_unavailable"},
		{name: "get missing", store: &handlerStore{getErr: ErrNotFound}, method: http.MethodGet, path: "/webhooks/1", wantStatus: http.StatusNotFound, wantCode: "webhook_not_found"},
		{name: "update missing", store: &handlerStore{updateErr: ErrNotFound}, method: http.MethodPatch, path: "/webhooks/1", body: `{"name":"Billing"}`, wantStatus: http.StatusNotFound, wantCode: "webhook_not_found"},
		{name: "update unavailable", store: &handlerStore{updateErr: ErrUnavailable}, method: http.MethodPatch, path: "/webhooks/1", body: `{"name":"Billing"}`, wantStatus: http.StatusServiceUnavailable, wantCode: "storage_unavailable"},
		{name: "delete missing", store: &handlerStore{deleteErr: ErrNotFound}, method: http.MethodDelete, path: "/webhooks/1", wantStatus: http.StatusNotFound, wantCode: "webhook_not_found"},
		{name: "deliveries unavailable", store: &handlerStore{deliveriesErr: ErrUnavailable}, method: http.MethodGet, path: "/webhooks/1/deliveries", wantStatus: http.StatusServiceUnavailable, wantCode: "storage_unavailable"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			handler := NewHandler(test.store, allowAllURL)
			recorder := httptest.NewRecorder()
			handler.ServeHTTP(recorder, handlerRequest(test.method, test.path, test.body, true))
			if recorder.Code != test.wantStatus {
				t.Fatalf("status = %d, body = %s, want %d", recorder.Code, recorder.Body.String(), test.wantStatus)
			}
			var response struct {
				Error struct {
					Code string `json:"code"`
				} `json:"error"`
			}
			if err := json.Unmarshal(recorder.Body.Bytes(), &response); err != nil {
				t.Fatalf("decode error response: %v", err)
			}
			if response.Error.Code != test.wantCode {
				t.Fatalf("error code = %q, want %q", response.Error.Code, test.wantCode)
			}
		})
	}
}

func TestHandlerReplaysDeliveries(t *testing.T) {
	store := &handlerStore{replayed: Delivery{ID: 4, EndpointID: 1, EventID: "evt-1", EventType: EventRecordCreated, Status: "pending"}}
	handler := NewHandler(store, allowAllURL)
	res := httptest.NewRecorder()
	handler.ServeHTTP(res, handlerRequest(http.MethodPost, "/webhooks/1/deliveries/4/replay", "", true))
	if res.Code != http.StatusAccepted {
		t.Fatalf("replay status = %d, body = %s", res.Code, res.Body.String())
	}
	var delivery Delivery
	if err := json.Unmarshal(res.Body.Bytes(), &delivery); err != nil {
		t.Fatalf("decode replay response: %v", err)
	}
	if delivery.ID != 4 || delivery.Status != "pending" {
		t.Fatalf("replayed delivery = %+v, want pending delivery 4", delivery)
	}
	if store.replayEndpointID != 1 || store.replayDeliveryID != 4 {
		t.Fatalf("store replay IDs = %d/%d, want 1/4", store.replayEndpointID, store.replayDeliveryID)
	}
}

func TestHandlerRejectsInvalidDeliveryReplays(t *testing.T) {
	tests := []struct {
		name   string
		method string
		path   string
		err    error
		status int
		code   string
		allow  string
	}{
		{name: "not replayable", method: http.MethodPost, path: "/webhooks/1/deliveries/4/replay", err: ErrDeliveryNotReplayable, status: http.StatusConflict, code: "delivery_not_replayable"},
		{name: "inactive endpoint", method: http.MethodPost, path: "/webhooks/1/deliveries/4/replay", err: ErrEndpointInactive, status: http.StatusConflict, code: "webhook_inactive"},
		{name: "missing endpoint", method: http.MethodPost, path: "/webhooks/1/deliveries/4/replay", err: ErrNotFound, status: http.StatusNotFound, code: "webhook_not_found"},
		{name: "missing delivery", method: http.MethodPost, path: "/webhooks/1/deliveries/4/replay", err: ErrDeliveryNotFound, status: http.StatusNotFound, code: "delivery_not_found"},
		{name: "storage unavailable", method: http.MethodPost, path: "/webhooks/1/deliveries/4/replay", err: ErrUnavailable, status: http.StatusServiceUnavailable, code: "storage_unavailable"},
		{name: "invalid delivery id", method: http.MethodPost, path: "/webhooks/1/deliveries/abc/replay", status: http.StatusBadRequest, code: "invalid_delivery_id"},
		{name: "wrong method", method: http.MethodGet, path: "/webhooks/1/deliveries/4/replay", status: http.StatusMethodNotAllowed, code: "method_not_allowed", allow: http.MethodPost},
		{name: "unknown path", method: http.MethodGet, path: "/webhooks/1/deliveries/4", status: http.StatusNotFound, code: "not_found"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			store := &handlerStore{replayErr: test.err}
			handler := NewHandler(store, allowAllURL)
			res := httptest.NewRecorder()
			handler.ServeHTTP(res, handlerRequest(test.method, test.path, "", true))
			if res.Code != test.status {
				t.Fatalf("status = %d, body = %s, want %d", res.Code, res.Body.String(), test.status)
			}
			var response struct {
				Error struct {
					Code string `json:"code"`
				} `json:"error"`
			}
			if err := json.Unmarshal(res.Body.Bytes(), &response); err != nil {
				t.Fatalf("decode error response: %v", err)
			}
			if response.Error.Code != test.code {
				t.Fatalf("error code = %q, want %q", response.Error.Code, test.code)
			}
			if test.allow != "" && res.Header().Get("Allow") != test.allow {
				t.Fatalf("Allow = %q, want %q", res.Header().Get("Allow"), test.allow)
			}
		})
	}
}
