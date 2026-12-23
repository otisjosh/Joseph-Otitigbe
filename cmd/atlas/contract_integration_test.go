package main

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/otisjosh/Joseph-Otitigbe/internal/audit"
	"github.com/otisjosh/Joseph-Otitigbe/internal/auth"
	"github.com/otisjosh/Joseph-Otitigbe/internal/postgres"
	"github.com/otisjosh/Joseph-Otitigbe/internal/records"
	"github.com/otisjosh/Joseph-Otitigbe/internal/webhooks"
)

func contractPool(t *testing.T) *pgxpool.Pool {
	t.Helper()
	databaseURL := os.Getenv("DATABASE_URL")
	if databaseURL == "" {
		t.Skip("DATABASE_URL is not set; PostgreSQL contract integration test skipped")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	root, err := pgxpool.New(ctx, databaseURL)
	if err != nil {
		t.Fatalf("connect contract-test database: %v", err)
	}
	schema := fmt.Sprintf("atlas_contract_%d", time.Now().UnixNano())
	quotedSchema := pgx.Identifier{schema}.Sanitize()
	if _, err := root.Exec(ctx, "CREATE SCHEMA "+quotedSchema); err != nil {
		root.Close()
		t.Fatalf("create contract-test schema: %v", err)
	}
	config, err := pgxpool.ParseConfig(databaseURL)
	if err != nil {
		_, _ = root.Exec(context.Background(), "DROP SCHEMA "+quotedSchema+" CASCADE")
		root.Close()
		t.Fatalf("parse contract-test database URL: %v", err)
	}
	if config.ConnConfig.RuntimeParams == nil {
		config.ConnConfig.RuntimeParams = make(map[string]string)
	}
	config.ConnConfig.RuntimeParams["search_path"] = quotedSchema
	pool, err := pgxpool.NewWithConfig(ctx, config)
	if err != nil {
		_, _ = root.Exec(context.Background(), "DROP SCHEMA "+quotedSchema+" CASCADE")
		root.Close()
		t.Fatalf("create contract-test pool: %v", err)
	}
	t.Cleanup(func() {
		pool.Close()
		dropCtx, dropCancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer dropCancel()
		_, _ = root.Exec(dropCtx, "DROP SCHEMA "+quotedSchema+" CASCADE")
		root.Close()
	})
	if err := postgres.RunMigrations(ctx, pool); err != nil {
		t.Fatalf("apply contract-test migrations: %v", err)
	}
	return pool
}

func TestAPIRouteContract(t *testing.T) {
	pool := contractPool(t)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	keyStore := postgres.NewKeyStore(pool)
	recordStore := postgres.NewStore(pool)
	manager := auth.NewKeyManager(keyStore)
	admin, adminToken, err := manager.Create(ctx, "contract-admin", auth.RoleAdmin, nil)
	if err != nil {
		t.Fatalf("create contract admin: %v", err)
	}
	_, writerToken, err := manager.Create(ctx, "contract-writer", auth.RoleWriter, &admin.ID)
	if err != nil {
		t.Fatalf("create contract writer: %v", err)
	}
	_, readerToken, err := manager.Create(ctx, "contract-reader", auth.RoleReader, &admin.ID)
	if err != nil {
		t.Fatalf("create contract reader: %v", err)
	}
	webhookStore := postgres.NewWebhookStore(pool)
	handler := routes(keyStore, recordStore, webhookStore, pool, newJSONLogger(io.Discard), nil, nil, nil)
	seenRequestIDs := make(map[string]bool)
	request := func(method, path, token, body string, headers ...string) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		for i := 0; i+1 < len(headers); i += 2 {
			req.Header.Add(headers[i], headers[i+1])
		}
		res := httptest.NewRecorder()
		handler.ServeHTTP(res, req)
		requestID := res.Header().Get("X-Request-ID")
		rawID, err := hex.DecodeString(requestID)
		if err != nil || len(rawID) != 16 || !regexp.MustCompile("^[0-9a-f]{32}$").MatchString(requestID) {
			t.Errorf("%s %s returned invalid X-Request-ID %q", method, path, requestID)
		}
		if seenRequestIDs[requestID] {
			t.Errorf("request ID %q was reused", requestID)
		}
		seenRequestIDs[requestID] = true
		return res
	}
	assertError := func(res *httptest.ResponseRecorder, status int, code string) {
		t.Helper()
		if res.Code != status {
			t.Fatalf("status = %d, want %d", res.Code, status)
		}
		if !strings.HasPrefix(res.Header().Get("Content-Type"), "application/json") {
			t.Fatalf("Content-Type = %q, want application/json", res.Header().Get("Content-Type"))
		}
		var payload struct {
			Error struct {
				Code    string `json:"code"`
				Message string `json:"message"`
			} `json:"error"`
		}
		if err := json.Unmarshal(res.Body.Bytes(), &payload); err != nil {
			t.Fatalf("decode error response JSON: %v", err)
		}
		if payload.Error.Code != code || payload.Error.Message == "" {
			t.Fatalf("error response = %+v, want code %q and message", payload.Error, code)
		}
	}

	health := request(http.MethodGet, "/healthz", "", "")
	if health.Code != http.StatusOK || health.Body.Len() != 0 {
		t.Fatalf("GET /healthz = %d %q, want empty 200", health.Code, health.Body.String())
	}
	ready := request(http.MethodGet, "/readyz", "", "")
	if ready.Code != http.StatusOK || !strings.Contains(ready.Body.String(), `"status":"ready"`) {
		t.Fatalf("GET /readyz = %d %q, want 200 ready JSON", ready.Code, ready.Body.String())
	}
	healthMethod := request(http.MethodPost, "/healthz", "", "")
	assertError(healthMethod, http.StatusMethodNotAllowed, "method_not_allowed")
	if healthMethod.Header().Get("Allow") != http.MethodGet {
		t.Errorf("POST /healthz Allow = %q, want GET", healthMethod.Header().Get("Allow"))
	}
	readyMethod := request(http.MethodPost, "/readyz", "", "")
	assertError(readyMethod, http.StatusMethodNotAllowed, "method_not_allowed")
	if readyMethod.Header().Get("Allow") != http.MethodGet {
		t.Errorf("POST /readyz Allow = %q, want GET", readyMethod.Header().Get("Allow"))
	}

	assertError(request(http.MethodGet, "/records/1", "", ""), http.StatusUnauthorized, "authentication_required")
	assertError(request(http.MethodGet, "/api-keys", "", ""), http.StatusUnauthorized, "authentication_required")
	assertError(request(http.MethodGet, "/roles", "", ""), http.StatusUnauthorized, "authentication_required")
	assertError(request(http.MethodGet, "/audit-logs", "", ""), http.StatusUnauthorized, "authentication_required")
	assertError(request(http.MethodGet, "/webhooks", "", ""), http.StatusUnauthorized, "authentication_required")
	assertError(request(http.MethodGet, "/audit-logs", readerToken, ""), http.StatusForbidden, "permission_denied")
	assertError(request(http.MethodGet, "/audit-logs", writerToken, ""), http.StatusForbidden, "permission_denied")
	assertError(request(http.MethodGet, "/webhooks", readerToken, ""), http.StatusForbidden, "permission_denied")
	assertError(request(http.MethodGet, "/webhooks", writerToken, ""), http.StatusForbidden, "permission_denied")

	roles := request(http.MethodGet, "/roles", adminToken, "")
	if roles.Code != http.StatusOK {
		t.Fatalf("GET /roles = %d, want 200", roles.Code)
	}
	var roleValues []auth.RoleInfo
	if err := json.Unmarshal(roles.Body.Bytes(), &roleValues); err != nil || len(roleValues) != 3 {
		t.Fatalf("GET /roles returned invalid role array: err=%v count=%d", err, len(roleValues))
	}

	keyList := request(http.MethodGet, "/api-keys", adminToken, "")
	if keyList.Code != http.StatusOK {
		t.Fatalf("GET /api-keys = %d, want 200", keyList.Code)
	}
	var listed []auth.KeyMetadata
	if err := json.Unmarshal(keyList.Body.Bytes(), &listed); err != nil || len(listed) < 3 {
		t.Fatalf("GET /api-keys returned invalid metadata array: err=%v", err)
	}
	decodeKeys := func(res *httptest.ResponseRecorder) []auth.KeyMetadata {
		t.Helper()
		var keys []auth.KeyMetadata
		if err := json.Unmarshal(res.Body.Bytes(), &keys); err != nil {
			t.Fatalf("decode API key list: %v", err)
		}
		return keys
	}
	adminFiltered := request(http.MethodGet, "/api-keys?role=admin", adminToken, "")
	if adminFiltered.Code != http.StatusOK {
		t.Fatalf("GET /api-keys?role=admin = %d", adminFiltered.Code)
	}
	adminKeys := decodeKeys(adminFiltered)
	if len(adminKeys) != 1 || adminKeys[0].ID != admin.ID || adminKeys[0].Role != auth.RoleAdmin {
		t.Fatalf("admin filter = %+v, want only admin %d", adminKeys, admin.ID)
	}
	readerFiltered := request(http.MethodGet, "/api-keys?role=reader", adminToken, "")
	if readerFiltered.Code != http.StatusOK {
		t.Fatalf("GET /api-keys?role=reader = %d", readerFiltered.Code)
	}
	for _, key := range decodeKeys(readerFiltered) {
		if key.Role != auth.RoleReader {
			t.Fatalf("reader filter returned role %q", key.Role)
		}
	}
	limitedKeys := request(http.MethodGet, "/api-keys?limit=1", adminToken, "")
	if limitedKeys.Code != http.StatusOK || len(decodeKeys(limitedKeys)) != 1 {
		t.Fatalf("GET /api-keys?limit=1 = %d %s", limitedKeys.Code, limitedKeys.Body)
	}
	cursorKeys := request(http.MethodGet, fmt.Sprintf("/api-keys?after_id=%d&limit=1", admin.ID), adminToken, "")
	if cursorKeys.Code != http.StatusOK {
		t.Fatalf("GET /api-keys cursor = %d", cursorKeys.Code)
	}
	cursorPage := decodeKeys(cursorKeys)
	if len(cursorPage) != 1 || cursorPage[0].ID <= admin.ID {
		t.Fatalf("cursor page = %+v, want one key after %d", cursorPage, admin.ID)
	}
	assertError(request(http.MethodGet, "/api-keys?role=owner", adminToken, ""), http.StatusBadRequest, "invalid_role")
	assertError(request(http.MethodGet, "/api-keys?status=pending", adminToken, ""), http.StatusBadRequest, "invalid_status")
	assertError(request(http.MethodGet, "/api-keys?limit=0", adminToken, ""), http.StatusBadRequest, "invalid_limit")
	assertError(request(http.MethodGet, "/api-keys?after_id=01", adminToken, ""), http.StatusBadRequest, "invalid_after_id")
	assertError(request(http.MethodGet, "/api-keys?unknown=1", adminToken, ""), http.StatusBadRequest, "invalid_query")
	apiKeyMethod := request(http.MethodPut, "/api-keys", adminToken, "")
	assertError(apiKeyMethod, http.StatusMethodNotAllowed, "method_not_allowed")
	if apiKeyMethod.Header().Get("Allow") != "GET, POST" {
		t.Errorf("PUT /api-keys Allow = %q, want GET, POST", apiKeyMethod.Header().Get("Allow"))
	}
	assertError(request(http.MethodPost, "/api-keys", writerToken, `{"name":"denied","role":"reader"}`), http.StatusForbidden, "permission_denied")

	webhookResponse := request(http.MethodPost, "/webhooks", adminToken, `{"name":"contract-webhook","url":"https://8.8.8.8/hooks","event_types":["record.created","record.updated","record.deleted"]}`)
	if webhookResponse.Code != http.StatusCreated || webhookResponse.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("POST /webhooks = %d Cache-Control=%q, want 201 no-store", webhookResponse.Code, webhookResponse.Header().Get("Cache-Control"))
	}
	var webhookEndpoint webhooks.EndpointWithSecret
	if err := json.Unmarshal(webhookResponse.Body.Bytes(), &webhookEndpoint); err != nil || webhookEndpoint.ID < 1 || webhookEndpoint.Secret == "" {
		t.Fatalf("POST /webhooks response invalid: err=%v", err)
	}

	recordBody := `{"name":"Contract Record","email":"contract@example.test"}`
	createdResponse := request(http.MethodPost, "/records", writerToken, recordBody)
	if createdResponse.Code != http.StatusCreated {
		t.Fatalf("POST /records = %d, want 201", createdResponse.Code)
	}
	var created records.Record
	if err := json.Unmarshal(createdResponse.Body.Bytes(), &created); err != nil || created.ID < 1 || created.Name != "Contract Record" {
		t.Fatalf("POST /records response invalid: err=%v", err)
	}
	gotResponse := request(http.MethodGet, fmt.Sprintf("/records/%d", created.ID), readerToken, "")
	if gotResponse.Code != http.StatusOK {
		t.Fatalf("GET /records/{id} = %d, want 200", gotResponse.Code)
	}
	var got records.Record
	if err := json.Unmarshal(gotResponse.Body.Bytes(), &got); err != nil || got.ID != created.ID || got.Email != created.Email {
		t.Fatalf("GET /records/{id} response invalid: err=%v", err)
	}
	secondResponse := request(http.MethodPost, "/records", writerToken, `{"name":"Contract Record Two","email":"contract-two@example.test"}`)
	if secondResponse.Code != http.StatusCreated {
		t.Fatalf("second POST /records = %d, want 201", secondResponse.Code)
	}
	var second records.Record
	if err := json.Unmarshal(secondResponse.Body.Bytes(), &second); err != nil || second.ID <= created.ID {
		t.Fatalf("second POST /records response invalid: err=%v", err)
	}
	assertError(request(http.MethodPost, "/records", readerToken, recordBody), http.StatusForbidden, "permission_denied")
	assertError(request(http.MethodPatch, fmt.Sprintf("/records/%d", created.ID), readerToken, `{"name":"Denied"}`), http.StatusForbidden, "permission_denied")
	assertError(request(http.MethodDelete, fmt.Sprintf("/records/%d", created.ID), readerToken, ""), http.StatusForbidden, "permission_denied")
	assertError(request(http.MethodPost, "/records", writerToken, "{"), http.StatusBadRequest, "invalid_json")
	assertError(request(http.MethodPost, "/records", writerToken, `{"name":"No Email","email":"bad"}`), http.StatusBadRequest, "invalid_record")
	assertError(request(http.MethodPost, "/records", writerToken, recordBody), http.StatusConflict, "duplicate_record")
	assertError(request(http.MethodGet, "/records/not-an-id", readerToken, ""), http.StatusBadRequest, "invalid_record_id")
	assertError(request(http.MethodGet, "/records/999999999", readerToken, ""), http.StatusNotFound, "not_found")

	patchedResponse := request(http.MethodPatch, fmt.Sprintf("/records/%d", second.ID), writerToken, `{"name":"Contract Record Two Updated"}`)
	if patchedResponse.Code != http.StatusOK {
		t.Fatalf("PATCH /records/{id} = %d, want 200", patchedResponse.Code)
	}
	var patched records.Record
	if err := json.Unmarshal(patchedResponse.Body.Bytes(), &patched); err != nil || patched.ID != second.ID || patched.Name != "Contract Record Two Updated" || patched.UpdatedAt.IsZero() {
		t.Fatalf("PATCH /records/{id} response invalid: err=%v record=%+v", err, patched)
	}
	assertError(request(http.MethodPatch, fmt.Sprintf("/records/%d", second.ID), writerToken, fmt.Sprintf(`{"email":%q}`, created.Email)), http.StatusConflict, "duplicate_record")
	assertError(request(http.MethodPatch, fmt.Sprintf("/records/%d", second.ID), writerToken, `{}`), http.StatusBadRequest, "invalid_record")
	assertError(request(http.MethodPatch, fmt.Sprintf("/records/%d", second.ID), writerToken, `{"email":"bad"}`), http.StatusBadRequest, "invalid_record")
	assertError(request(http.MethodPatch, fmt.Sprintf("/records/%d", second.ID), writerToken, `{"name":"X","extra":true}`), http.StatusBadRequest, "invalid_json")
	assertError(request(http.MethodPatch, "/records/not-an-id", writerToken, `{"name":"X"}`), http.StatusBadRequest, "invalid_record_id")
	assertError(request(http.MethodPatch, "/records/999999999", writerToken, `{"name":"X"}`), http.StatusNotFound, "not_found")
	recordPathMethod := request(http.MethodPut, fmt.Sprintf("/records/%d", second.ID), writerToken, "")
	assertError(recordPathMethod, http.StatusMethodNotAllowed, "method_not_allowed")
	if recordPathMethod.Header().Get("Allow") != "GET, PATCH, DELETE" {
		t.Errorf("PUT /records/{id} Allow = %q, want GET, PATCH, DELETE", recordPathMethod.Header().Get("Allow"))
	}
	assertError(request(http.MethodGet, "/records", "", ""), http.StatusUnauthorized, "authentication_required")
	listResponse := request(http.MethodGet, "/records?limit=1", readerToken, "")
	if listResponse.Code != http.StatusOK {
		t.Fatalf("GET /records = %d, want 200", listResponse.Code)
	}
	var listPage struct {
		Records    []records.Record `json:"records"`
		NextCursor string           `json:"next_cursor"`
	}
	if err := json.Unmarshal(listResponse.Body.Bytes(), &listPage); err != nil || len(listPage.Records) != 1 || listPage.Records[0].ID != second.ID || listPage.NextCursor == "" {
		t.Fatalf("GET /records response invalid: err=%v page=%+v", err, listPage)
	}
	nextList := request(http.MethodGet, "/records?limit=1&cursor="+listPage.NextCursor, readerToken, "")
	var nextListPage struct {
		Records    []records.Record `json:"records"`
		NextCursor string           `json:"next_cursor"`
	}
	if nextList.Code != http.StatusOK || json.Unmarshal(nextList.Body.Bytes(), &nextListPage) != nil || len(nextListPage.Records) != 1 || nextListPage.Records[0].ID != created.ID || nextListPage.NextCursor != "" {
		t.Fatalf("GET /records cursor response invalid: status=%d page=%+v", nextList.Code, nextListPage)
	}
	assertError(request(http.MethodGet, "/records?limit=0", readerToken, ""), http.StatusBadRequest, "invalid_limit")
	assertError(request(http.MethodGet, "/records?cursor=bad", readerToken, ""), http.StatusBadRequest, "invalid_cursor")
	deletedRecord := request(http.MethodDelete, fmt.Sprintf("/records/%d", created.ID), writerToken, "")
	if deletedRecord.Code != http.StatusNoContent || deletedRecord.Body.Len() != 0 {
		t.Fatalf("DELETE /records/{id} = %d %q, want empty 204", deletedRecord.Code, deletedRecord.Body.String())
	}
	assertError(request(http.MethodGet, fmt.Sprintf("/records/%d", created.ID), readerToken, ""), http.StatusNotFound, "not_found")
	assertError(request(http.MethodDelete, fmt.Sprintf("/records/%d", created.ID), writerToken, ""), http.StatusNotFound, "not_found")
	assertError(request(http.MethodDelete, "/records/999999999", writerToken, ""), http.StatusNotFound, "not_found")
	recordMethod := request(http.MethodPut, "/records", writerToken, "")
	assertError(recordMethod, http.StatusMethodNotAllowed, "method_not_allowed")
	if recordMethod.Header().Get("Allow") != "GET, POST" {
		t.Errorf("PUT /records Allow = %q, want GET, POST", recordMethod.Header().Get("Allow"))
	}

	webhookList := request(http.MethodGet, "/webhooks", adminToken, "")
	if webhookList.Code != http.StatusOK {
		t.Fatalf("GET /webhooks = %d, want 200", webhookList.Code)
	}
	var webhookPage struct {
		Webhooks []webhooks.Endpoint `json:"webhooks"`
	}
	if err := json.Unmarshal(webhookList.Body.Bytes(), &webhookPage); err != nil || len(webhookPage.Webhooks) != 1 || webhookPage.Webhooks[0].ID != webhookEndpoint.ID {
		t.Fatalf("GET /webhooks response invalid: err=%v page=%+v", err, webhookPage)
	}
	webhookGet := request(http.MethodGet, fmt.Sprintf("/webhooks/%d", webhookEndpoint.ID), adminToken, "")
	if webhookGet.Code != http.StatusOK {
		t.Fatalf("GET /webhooks/{id} = %d, want 200", webhookGet.Code)
	}
	webhookPatch := request(http.MethodPatch, fmt.Sprintf("/webhooks/%d", webhookEndpoint.ID), adminToken,
		`{"name":"contract-updated","event_types":["record.created","record.updated"]}`)
	if webhookPatch.Code != http.StatusOK {
		t.Fatalf("PATCH /webhooks/{id} = %d body=%s, want 200", webhookPatch.Code, webhookPatch.Body.String())
	}
	var patchedWebhook webhooks.Endpoint
	if err := json.Unmarshal(webhookPatch.Body.Bytes(), &patchedWebhook); err != nil || patchedWebhook.Name != "contract-updated" || len(patchedWebhook.EventTypes) != 2 || patchedWebhook.UpdatedAt.IsZero() {
		t.Fatalf("PATCH /webhooks/{id} response invalid: err=%v endpoint=%+v", err, patchedWebhook)
	}
	assertError(request(http.MethodPatch, fmt.Sprintf("/webhooks/%d", webhookEndpoint.ID), adminToken, `{}`), http.StatusBadRequest, "invalid_webhook")
	assertError(request(http.MethodPatch, fmt.Sprintf("/webhooks/%d", webhookEndpoint.ID), adminToken, `{"event_types":["record.archived"]}`), http.StatusBadRequest, "invalid_event_type")
	assertError(request(http.MethodPatch, fmt.Sprintf("/webhooks/%d", webhookEndpoint.ID), adminToken, `{"url":"http://127.0.0.1/hooks"}`), http.StatusBadRequest, "invalid_webhook_url")
	assertError(request(http.MethodPatch, fmt.Sprintf("/webhooks/%d", webhookEndpoint.ID), adminToken, `{"name":"contract","extra":1}`), http.StatusBadRequest, "invalid_json")
	assertError(request(http.MethodPatch, "/webhooks/bad-id", adminToken, `{"name":"contract"}`), http.StatusBadRequest, "invalid_webhook_id")
	assertError(request(http.MethodPatch, "/webhooks/999999999", adminToken, `{"name":"contract"}`), http.StatusNotFound, "webhook_not_found")
	webhookPatchMethod := request(http.MethodPut, fmt.Sprintf("/webhooks/%d", webhookEndpoint.ID), adminToken, "")
	assertError(webhookPatchMethod, http.StatusMethodNotAllowed, "method_not_allowed")
	if webhookPatchMethod.Header().Get("Allow") != "GET, PATCH, DELETE" {
		t.Errorf("PUT /webhooks/{id} Allow = %q, want GET, PATCH, DELETE", webhookPatchMethod.Header().Get("Allow"))
	}
	deliveriesResponse := request(http.MethodGet, fmt.Sprintf("/webhooks/%d/deliveries?limit=1", webhookEndpoint.ID), adminToken, "")
	if deliveriesResponse.Code != http.StatusOK {
		t.Fatalf("GET /webhooks/{id}/deliveries = %d, want 200", deliveriesResponse.Code)
	}
	var deliveryPage struct {
		Deliveries []webhooks.Delivery `json:"deliveries"`
	}
	if err := json.Unmarshal(deliveriesResponse.Body.Bytes(), &deliveryPage); err != nil || len(deliveryPage.Deliveries) != 1 || deliveryPage.Deliveries[0].Status != "pending" {
		t.Fatalf("GET /webhooks/{id}/deliveries response invalid: err=%v page=%+v", err, deliveryPage)
	}
	deliveryID := deliveryPage.Deliveries[0].ID
	replayPath := fmt.Sprintf("/webhooks/%d/deliveries/%d/replay", webhookEndpoint.ID, deliveryID)
	assertError(request(http.MethodPost, replayPath, adminToken, ""), http.StatusConflict, "delivery_not_replayable")
	assertError(request(http.MethodPost, fmt.Sprintf("/webhooks/%d/deliveries/999999999/replay", webhookEndpoint.ID), adminToken, ""), http.StatusNotFound, "delivery_not_found")
	assertError(request(http.MethodPost, fmt.Sprintf("/webhooks/999999999/deliveries/%d/replay", deliveryID), adminToken, ""), http.StatusNotFound, "webhook_not_found")
	assertError(request(http.MethodPost, fmt.Sprintf("/webhooks/%d/deliveries/bad-id/replay", webhookEndpoint.ID), adminToken, ""), http.StatusBadRequest, "invalid_delivery_id")
	replayMethod := request(http.MethodGet, replayPath, adminToken, "")
	assertError(replayMethod, http.StatusMethodNotAllowed, "method_not_allowed")
	if replayMethod.Header().Get("Allow") != http.MethodPost {
		t.Fatalf("GET replay Allow = %q, want POST", replayMethod.Header().Get("Allow"))
	}
	jobs, err := webhookStore.ClaimDeliveries(ctx, 10, time.Minute)
	if err != nil || len(jobs) != 4 {
		t.Fatalf("ClaimDeliveries() = %+v, error = %v, want four jobs", jobs, err)
	}
	for _, job := range jobs {
		if err := webhookStore.FailDelivery(ctx, job.ID, job.ClaimToken, time.Now().UTC(), "contract failure", true); err != nil {
			t.Fatalf("FailDelivery() error = %v", err)
		}
	}
	replay := request(http.MethodPost, replayPath, adminToken, "")
	if replay.Code != http.StatusAccepted {
		t.Fatalf("POST replay = %d body=%s, want 202", replay.Code, replay.Body.String())
	}
	var replayed webhooks.Delivery
	if err := json.Unmarshal(replay.Body.Bytes(), &replayed); err != nil || replayed.ID != deliveryID || replayed.Status != "pending" || replayed.Attempts != 0 {
		t.Fatalf("replay response invalid: err=%v delivery=%+v", err, replayed)
	}
	rotatePath := fmt.Sprintf("/webhooks/%d/rotate-secret", webhookEndpoint.ID)
	rotated := request(http.MethodPost, rotatePath, adminToken, "")
	if rotated.Code != http.StatusOK || rotated.Header().Get("Cache-Control") != "no-store" || rotated.Header().Get("Pragma") != "no-cache" {
		t.Fatalf("POST rotate-secret = %d Cache-Control=%q Pragma=%q, want 200 no-store/no-cache", rotated.Code, rotated.Header().Get("Cache-Control"), rotated.Header().Get("Pragma"))
	}
	var rotatedEndpoint webhooks.EndpointWithSecret
	if err := json.Unmarshal(rotated.Body.Bytes(), &rotatedEndpoint); err != nil || rotatedEndpoint.ID != webhookEndpoint.ID || len(rotatedEndpoint.Secret) != 43 || rotatedEndpoint.Secret == webhookEndpoint.Secret {
		t.Fatalf("rotate-secret response invalid: err=%v id=%d secret_length=%d", err, rotatedEndpoint.ID, len(rotatedEndpoint.Secret))
	}
	rotatedGet := request(http.MethodGet, fmt.Sprintf("/webhooks/%d", webhookEndpoint.ID), adminToken, "")
	if rotatedGet.Code != http.StatusOK || strings.Contains(rotatedGet.Body.String(), rotatedEndpoint.Secret) {
		t.Fatalf("GET endpoint after rotation = %d, want 200 without the signing secret", rotatedGet.Code)
	}
	assertError(request(http.MethodPost, rotatePath, writerToken, ""), http.StatusForbidden, "permission_denied")
	assertError(request(http.MethodPost, rotatePath, readerToken, ""), http.StatusForbidden, "permission_denied")
	rotateMethod := request(http.MethodGet, rotatePath, adminToken, "")
	assertError(rotateMethod, http.StatusMethodNotAllowed, "method_not_allowed")
	if rotateMethod.Header().Get("Allow") != http.MethodPost {
		t.Fatalf("GET rotate-secret Allow = %q, want POST", rotateMethod.Header().Get("Allow"))
	}
	assertError(request(http.MethodPost, "/webhooks/bad-id/rotate-secret", adminToken, ""), http.StatusBadRequest, "invalid_webhook_id")
	assertError(request(http.MethodPost, "/webhooks/999999999/rotate-secret", adminToken, ""), http.StatusNotFound, "webhook_not_found")
	webhookDeleted := request(http.MethodDelete, fmt.Sprintf("/webhooks/%d", webhookEndpoint.ID), adminToken, "")
	if webhookDeleted.Code != http.StatusOK || !strings.Contains(webhookDeleted.Body.String(), `"active":false`) {
		t.Fatalf("DELETE /webhooks/{id} = %d body=%s, want inactive endpoint", webhookDeleted.Code, webhookDeleted.Body.String())
	}
	deliveriesAfterDelete := request(http.MethodGet, fmt.Sprintf("/webhooks/%d/deliveries?limit=10", webhookEndpoint.ID), adminToken, "")
	var deletedDeliveries struct {
		Deliveries []webhooks.Delivery `json:"deliveries"`
	}
	if err := json.Unmarshal(deliveriesAfterDelete.Body.Bytes(), &deletedDeliveries); err != nil || len(deletedDeliveries.Deliveries) != 4 {
		t.Fatalf("GET /webhooks/{id}/deliveries after delete invalid: err=%v page=%+v", err, deletedDeliveries)
	}
	for _, delivery := range deletedDeliveries.Deliveries {
		if delivery.Status != "failed" {
			t.Fatalf("delivery after endpoint deletion = %+v, want failed", delivery)
		}
	}
	assertError(request(http.MethodPost, replayPath, adminToken, ""), http.StatusConflict, "webhook_inactive")
	assertError(request(http.MethodPost, rotatePath, adminToken, ""), http.StatusConflict, "webhook_inactive")
	reactivated := request(http.MethodPatch, fmt.Sprintf("/webhooks/%d", webhookEndpoint.ID), adminToken, `{"active":true}`)
	if reactivated.Code != http.StatusOK {
		t.Fatalf("PATCH /webhooks/{id} reactivate = %d body=%s, want 200", reactivated.Code, reactivated.Body.String())
	}
	var reactivatedEndpoint webhooks.Endpoint
	if err := json.Unmarshal(reactivated.Body.Bytes(), &reactivatedEndpoint); err != nil || !reactivatedEndpoint.Active {
		t.Fatalf("reactivated endpoint invalid: err=%v endpoint=%+v", err, reactivatedEndpoint)
	}
	deactivated := request(http.MethodPatch, fmt.Sprintf("/webhooks/%d", webhookEndpoint.ID), adminToken, `{"active":false}`)
	if deactivated.Code != http.StatusOK {
		t.Fatalf("PATCH /webhooks/{id} deactivate = %d body=%s, want 200", deactivated.Code, deactivated.Body.String())
	}
	var deactivatedEndpoint webhooks.Endpoint
	if err := json.Unmarshal(deactivated.Body.Bytes(), &deactivatedEndpoint); err != nil || deactivatedEndpoint.Active {
		t.Fatalf("deactivated endpoint invalid: err=%v endpoint=%+v", err, deactivatedEndpoint)
	}
	assertError(request(http.MethodGet, "/webhooks/999999999", adminToken, ""), http.StatusNotFound, "webhook_not_found")
	assertError(request(http.MethodGet, "/webhooks/bad-id", adminToken, ""), http.StatusBadRequest, "invalid_webhook_id")
	assertError(request(http.MethodGet, fmt.Sprintf("/webhooks/%d/deliveries?limit=0", webhookEndpoint.ID), adminToken, ""), http.StatusBadRequest, "invalid_limit")
	assertError(request(http.MethodPost, "/webhooks", adminToken, `{"name":"blocked","url":"http://127.0.0.1/hooks","event_types":["record.created"]}`), http.StatusBadRequest, "invalid_webhook_url")
	assertError(request(http.MethodPost, "/webhooks", adminToken, `{"name":"bad","url":"https://8.8.8.8/hooks","event_types":["record.archived"]}`), http.StatusBadRequest, "invalid_event_type")
	assertError(request(http.MethodPost, "/webhooks", adminToken, "{"), http.StatusBadRequest, "invalid_json")
	webhookMethod := request(http.MethodPut, "/webhooks", adminToken, "")
	assertError(webhookMethod, http.StatusMethodNotAllowed, "method_not_allowed")
	if webhookMethod.Header().Get("Allow") != "GET, POST" {
		t.Errorf("PUT /webhooks Allow = %q, want GET, POST", webhookMethod.Header().Get("Allow"))
	}

	createKey := request(http.MethodPost, "/api-keys", adminToken, `{"name":"contract-managed","role":"reader"}`)
	if createKey.Code != http.StatusCreated || createKey.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("POST /api-keys = %d Cache-Control=%q, want 201 no-store", createKey.Code, createKey.Header().Get("Cache-Control"))
	}
	var provisioned struct {
		auth.KeyMetadata
		APIKey string `json:"api_key"`
	}
	if err := json.Unmarshal(createKey.Body.Bytes(), &provisioned); err != nil || provisioned.ID < 1 || provisioned.APIKey == "" {
		t.Fatalf("POST /api-keys response invalid: err=%v", err)
	}
	futureExpiry := time.Now().UTC().Add(2 * time.Hour).Truncate(time.Second)
	expirySet := request(http.MethodPatch, fmt.Sprintf("/api-keys/%d/expiry", provisioned.ID), adminToken, fmt.Sprintf(`{"expires_at":%q}`, futureExpiry.Format(time.RFC3339)))
	if expirySet.Code != http.StatusOK {
		t.Fatalf("PATCH /api-keys/{id}/expiry = %d %s", expirySet.Code, expirySet.Body)
	}
	var expiryMetadata auth.KeyMetadata
	if err := json.Unmarshal(expirySet.Body.Bytes(), &expiryMetadata); err != nil || expiryMetadata.ExpiresAt == nil || !expiryMetadata.ExpiresAt.Equal(futureExpiry) {
		t.Fatalf("expiry response invalid: err=%v expiry=%v", err, expiryMetadata.ExpiresAt)
	}
	expiryCleared := request(http.MethodPatch, fmt.Sprintf("/api-keys/%d/expiry", provisioned.ID), adminToken, `{"expires_at":null}`)
	if expiryCleared.Code != http.StatusOK {
		t.Fatalf("clear /api-keys/{id}/expiry = %d %s", expiryCleared.Code, expiryCleared.Body)
	}
	if err := json.Unmarshal(expiryCleared.Body.Bytes(), &expiryMetadata); err != nil || expiryMetadata.ExpiresAt != nil {
		t.Fatalf("cleared expiry response invalid: err=%v expiry=%v", err, expiryMetadata.ExpiresAt)
	}
	assertError(request(http.MethodPatch, fmt.Sprintf("/api-keys/%d/expiry", provisioned.ID), adminToken, `{"expires_at":"2020-01-01T00:00:00Z"}`), http.StatusBadRequest, "invalid_expiry")
	assertError(request(http.MethodPatch, fmt.Sprintf("/api-keys/%d/expiry", provisioned.ID), adminToken, `{}`), http.StatusBadRequest, "invalid_json")
	expiryMethod := request(http.MethodGet, fmt.Sprintf("/api-keys/%d/expiry", provisioned.ID), adminToken, "")
	assertError(expiryMethod, http.StatusMethodNotAllowed, "method_not_allowed")
	if expiryMethod.Header().Get("Allow") != http.MethodPatch {
		t.Errorf("GET /api-keys/{id}/expiry Allow = %q, want PATCH", expiryMethod.Header().Get("Allow"))
	}
	keyPathMethod := request(http.MethodGet, fmt.Sprintf("/api-keys/%d", provisioned.ID), adminToken, "")
	assertError(keyPathMethod, http.StatusMethodNotAllowed, "method_not_allowed")
	if keyPathMethod.Header().Get("Allow") != "PATCH, DELETE" {
		t.Errorf("GET /api-keys/{id} Allow = %q, want PATCH, DELETE", keyPathMethod.Header().Get("Allow"))
	}
	roleChanged := request(http.MethodPatch, fmt.Sprintf("/api-keys/%d/role", provisioned.ID), adminToken, `{"role":"writer"}`)
	if roleChanged.Code != http.StatusOK || !strings.Contains(roleChanged.Body.String(), `"role":"writer"`) {
		t.Fatalf("PATCH /api-keys/{id}/role = %d", roleChanged.Code)
	}
	assertError(request(http.MethodPatch, fmt.Sprintf("/api-keys/%d/role", provisioned.ID), adminToken, `{"role":"invalid"}`), http.StatusBadRequest, "invalid_role")
	assertError(request(http.MethodPatch, "/api-keys/bad-id/role", adminToken, `{"role":"writer"}`), http.StatusBadRequest, "invalid_api_key_id")
	assertError(request(http.MethodDelete, "/api-keys/999999999", adminToken, ""), http.StatusNotFound, "api_key_not_found")
	assertError(request(http.MethodPatch, fmt.Sprintf("/api-keys/%d/role", admin.ID), adminToken, `{"role":"reader"}`), http.StatusConflict, "last_admin_required")
	deleted := request(http.MethodDelete, fmt.Sprintf("/api-keys/%d", provisioned.ID), adminToken, "")
	if deleted.Code != http.StatusOK || !strings.Contains(deleted.Body.String(), `"revoked_at"`) {
		t.Fatalf("DELETE /api-keys/{id} = %d", deleted.Code)
	}
	assertError(request(http.MethodPatch, fmt.Sprintf("/api-keys/%d/expiry", provisioned.ID), adminToken, `{"expires_at":null}`), http.StatusConflict, "api_key_inactive")
	revokedKeys := request(http.MethodGet, "/api-keys?status=revoked", adminToken, "")
	if revokedKeys.Code != http.StatusOK {
		t.Fatalf("GET /api-keys?status=revoked = %d", revokedKeys.Code)
	}
	foundRevoked := false
	for _, key := range decodeKeys(revokedKeys) {
		if key.RevokedAt == nil {
			t.Fatalf("revoked filter returned active key %d", key.ID)
		}
		if key.ID == provisioned.ID {
			foundRevoked = true
		}
	}
	if !foundRevoked {
		t.Fatalf("revoked filter omitted provisioned key %d", provisioned.ID)
	}
	activeKeys := request(http.MethodGet, "/api-keys?status=active", adminToken, "")
	if activeKeys.Code != http.StatusOK {
		t.Fatalf("GET /api-keys?status=active = %d", activeKeys.Code)
	}
	for _, key := range decodeKeys(activeKeys) {
		if key.ID == provisioned.ID || key.RevokedAt != nil {
			t.Fatalf("active filter returned revoked key %d", key.ID)
		}
	}
	assertError(request(http.MethodGet, "/records/1", provisioned.APIKey, ""), http.StatusUnauthorized, "invalid_api_key")

	auditPage := request(http.MethodGet, "/audit-logs?limit=1", adminToken, "")
	if auditPage.Code != http.StatusOK {
		t.Fatalf("GET /audit-logs = %d, want 200", auditPage.Code)
	}
	var page struct {
		Events []audit.Event `json:"events"`
	}
	if err := json.Unmarshal(auditPage.Body.Bytes(), &page); err != nil || len(page.Events) != 1 {
		t.Fatalf("audit page invalid: err=%v count=%d", err, len(page.Events))
	}
	nextPage := request(http.MethodGet, fmt.Sprintf("/audit-logs?limit=1&before_id=%d", page.Events[0].ID), adminToken, "")
	var next struct {
		Events []audit.Event `json:"events"`
	}
	if nextPage.Code != http.StatusOK || json.Unmarshal(nextPage.Body.Bytes(), &next) != nil || len(next.Events) != 1 || next.Events[0].ID >= page.Events[0].ID {
		t.Fatalf("exclusive audit cursor behavior incorrect: status=%d events=%d", nextPage.Code, len(next.Events))
	}
	auditEvents := func(res *httptest.ResponseRecorder) []audit.Event {
		t.Helper()
		if res.Code != http.StatusOK {
			t.Fatalf("audit filter status = %d, body = %s", res.Code, res.Body.String())
		}
		var page struct {
			Events []audit.Event `json:"events"`
		}
		if err := json.Unmarshal(res.Body.Bytes(), &page); err != nil {
			t.Fatalf("decode audit filter response: %v", err)
		}
		return page.Events
	}
	if err := postgres.NewAuditStore(pool).RecordAuthentication(ctx, audit.OutcomeFailure, "invalid_credential", "0123456789abcdef0123456789abcdef", nil); err != nil {
		t.Fatalf("record authentication audit event: %v", err)
	}
	recordAudit := auditEvents(request(http.MethodGet, "/audit-logs?action=record.created&limit=10", adminToken, ""))
	if len(recordAudit) < 2 {
		t.Fatalf("action filter events = %d, want at least 2", len(recordAudit))
	}
	for _, event := range recordAudit {
		if event.Action != "record.created" {
			t.Fatalf("action filter returned %q, want record.created", event.Action)
		}
	}
	authAudit := auditEvents(request(http.MethodGet, "/audit-logs?resource_type=authentication&outcome=failure&limit=10", adminToken, ""))
	if len(authAudit) != 1 || authAudit[0].Outcome != audit.OutcomeFailure {
		t.Fatalf("authentication filter events = %+v, want one failure", authAudit)
	}
	actorAudit := auditEvents(request(http.MethodGet, fmt.Sprintf("/audit-logs?actor_key_id=%d&limit=10", admin.ID), adminToken, ""))
	if len(actorAudit) == 0 {
		t.Fatal("actor filter returned no events")
	}
	for _, event := range actorAudit {
		if event.ActorKeyID == nil || *event.ActorKeyID != admin.ID {
			t.Fatalf("actor filter returned actor %v, want %d", event.ActorKeyID, admin.ID)
		}
	}
	since := time.Now().Add(-time.Hour).UTC().Format(time.RFC3339)
	until := time.Now().Add(time.Hour).UTC().Format(time.RFC3339)
	timeAudit := auditEvents(request(http.MethodGet, fmt.Sprintf("/audit-logs?since=%s&until=%s&limit=10", since, until), adminToken, ""))
	if len(timeAudit) == 0 {
		t.Fatal("time range filter returned no events")
	}
	assertError(request(http.MethodGet, "/audit-logs?limit=501", adminToken, ""), http.StatusBadRequest, "invalid_limit")
	assertError(request(http.MethodGet, "/audit-logs?before_id=01", adminToken, ""), http.StatusBadRequest, "invalid_before_id")
	assertError(request(http.MethodGet, "/audit-logs?action=", adminToken, ""), http.StatusBadRequest, "invalid_action")
	assertError(request(http.MethodGet, "/audit-logs?resource_type=bogus", adminToken, ""), http.StatusBadRequest, "invalid_resource_type")
	assertError(request(http.MethodGet, "/audit-logs?actor_key_id=0", adminToken, ""), http.StatusBadRequest, "invalid_actor_key_id")
	assertError(request(http.MethodGet, "/audit-logs?outcome=bogus", adminToken, ""), http.StatusBadRequest, "invalid_outcome")
	assertError(request(http.MethodGet, "/audit-logs?since=bad", adminToken, ""), http.StatusBadRequest, "invalid_since")
	assertError(request(http.MethodGet, "/audit-logs?until=bad", adminToken, ""), http.StatusBadRequest, "invalid_until")
	assertError(request(http.MethodGet, "/audit-logs?since=2026-01-02T00:00:00Z&until=2026-01-01T00:00:00Z", adminToken, ""), http.StatusBadRequest, "invalid_time_range")
	assertError(request(http.MethodGet, "/audit-logs?unknown=1", adminToken, ""), http.StatusBadRequest, "invalid_query")
	assertError(request(http.MethodGet, "/audit-logs?limit=1&limit=2", adminToken, ""), http.StatusBadRequest, "invalid_query")
	assertError(request(http.MethodPost, "/audit-logs", adminToken, ""), http.StatusMethodNotAllowed, "method_not_allowed")
	assertError(request(http.MethodPost, "/roles", adminToken, ""), http.StatusMethodNotAllowed, "method_not_allowed")

	bulkBody := `{"records":[{"name":"Bulk One","email":"bulk-one@example.test"},{"name":"Bulk Two","email":"bulk-two@example.test"}]}`
	bulkResponse := request(http.MethodPost, "/records/bulk", writerToken, bulkBody)
	if bulkResponse.Code != http.StatusCreated {
		t.Fatalf("POST /records/bulk = %d %q, want 201", bulkResponse.Code, bulkResponse.Body.String())
	}
	var bulkCreated struct {
		Records []records.Record `json:"records"`
	}
	if err := json.Unmarshal(bulkResponse.Body.Bytes(), &bulkCreated); err != nil || len(bulkCreated.Records) != 2 || bulkCreated.Records[0].Name != "Bulk One" || bulkCreated.Records[1].Name != "Bulk Two" {
		t.Fatalf("POST /records/bulk response invalid: err=%v records=%+v", err, bulkCreated.Records)
	}
	if res := request(http.MethodGet, fmt.Sprintf("/records/%d", bulkCreated.Records[0].ID), readerToken, ""); res.Code != http.StatusOK {
		t.Fatalf("GET bulk-created record = %d, want 200", res.Code)
	}
	assertError(request(http.MethodPost, "/records/bulk", readerToken, bulkBody), http.StatusForbidden, "permission_denied")
	assertError(request(http.MethodPost, "/records/bulk", writerToken, `{"records":[{"name":"New","email":"bulk-new@example.test"},{"name":"Duplicate","email":"BULK-ONE@example.test"}]}`), http.StatusConflict, "duplicate_record")
	notCreated := request(http.MethodGet, "/records?email=bulk-new@example.test&limit=10", readerToken, "")
	var notCreatedPage struct {
		Records []records.Record `json:"records"`
	}
	if notCreated.Code != http.StatusOK || json.Unmarshal(notCreated.Body.Bytes(), &notCreatedPage) != nil || len(notCreatedPage.Records) != 0 {
		t.Fatalf("failed bulk batch created records: status=%d body=%s", notCreated.Code, notCreated.Body.String())
	}
	assertError(request(http.MethodPost, "/records/bulk", writerToken, `{"records":[]}`), http.StatusBadRequest, "invalid_record")
	assertError(request(http.MethodPost, "/records/bulk", writerToken, `{"records":[{"name":"Bad","email":"bad"}]}`), http.StatusBadRequest, "invalid_record")
	assertError(request(http.MethodPost, "/records/bulk", writerToken, `{"records":[{"name":"Ada","email":"ada@example.test"}],"extra":true}`), http.StatusBadRequest, "invalid_json")
	assertError(request(http.MethodPost, "/records/bulk", writerToken, `{"records":[{"name":"Ada","email":"ada@example.test"}]} trailing`), http.StatusBadRequest, "invalid_json")
	bulkMethod := request(http.MethodGet, "/records/bulk", writerToken, "")
	assertError(bulkMethod, http.StatusMethodNotAllowed, "method_not_allowed")
	if bulkMethod.Header().Get("Allow") != http.MethodPost {
		t.Fatalf("GET /records/bulk Allow = %q, want POST", bulkMethod.Header().Get("Allow"))
	}

	countRecords := func(email string) int {
		t.Helper()
		res := request(http.MethodGet, "/records?email="+email+"&limit=10", readerToken, "")
		if res.Code != http.StatusOK {
			t.Fatalf("GET /records?email=%s = %d %q", email, res.Code, res.Body.String())
		}
		var page struct {
			Records []records.Record `json:"records"`
		}
		if err := json.Unmarshal(res.Body.Bytes(), &page); err != nil {
			t.Fatalf("decode records for %s: %v", email, err)
		}
		return len(page.Records)
	}

	idempotentSingleBody := `{"name":"Idempotent One","email":"idempotent-one@example.test"}`
	idempotentSingleFirst := request(http.MethodPost, "/records", writerToken, idempotentSingleBody, "Idempotency-Key", "contract-single-key")
	if idempotentSingleFirst.Code != http.StatusCreated {
		t.Fatalf("POST /records with idempotency key = %d %q, want 201", idempotentSingleFirst.Code, idempotentSingleFirst.Body.String())
	}
	idempotentSingleReplay := request(http.MethodPost, "/records", writerToken, idempotentSingleBody, "Idempotency-Key", "contract-single-key")
	if idempotentSingleReplay.Code != http.StatusCreated || idempotentSingleReplay.Body.String() != idempotentSingleFirst.Body.String() {
		t.Fatalf("idempotent single replay = %d %q, want original 201 %q", idempotentSingleReplay.Code, idempotentSingleReplay.Body.String(), idempotentSingleFirst.Body.String())
	}
	assertError(request(http.MethodPost, "/records", writerToken, `{"name":"Different","email":"idempotent-different@example.test"}`, "Idempotency-Key", "contract-single-key"), http.StatusConflict, "idempotency_key_reused")
	if got := countRecords("idempotent-one@example.test"); got != 1 {
		t.Fatalf("idempotent single record count = %d, want 1", got)
	}

	idempotentBulkBody := `{"records":[{"name":"Idempotent Bulk A","email":"idempotent-bulk-a@example.test"},{"name":"Idempotent Bulk B","email":"idempotent-bulk-b@example.test"}]}`
	idempotentBulkFirst := request(http.MethodPost, "/records/bulk", writerToken, idempotentBulkBody, "Idempotency-Key", "contract-bulk-key")
	if idempotentBulkFirst.Code != http.StatusCreated {
		t.Fatalf("POST /records/bulk with idempotency key = %d %q, want 201", idempotentBulkFirst.Code, idempotentBulkFirst.Body.String())
	}
	idempotentBulkReplay := request(http.MethodPost, "/records/bulk", writerToken, idempotentBulkBody, "Idempotency-Key", "contract-bulk-key")
	if idempotentBulkReplay.Code != http.StatusCreated || idempotentBulkReplay.Body.String() != idempotentBulkFirst.Body.String() {
		t.Fatalf("idempotent bulk replay = %d %q, want original 201 %q", idempotentBulkReplay.Code, idempotentBulkReplay.Body.String(), idempotentBulkFirst.Body.String())
	}
	assertError(request(http.MethodPost, "/records/bulk", writerToken, `{"records":[{"name":"Different Bulk","email":"idempotent-bulk-different@example.test"}]}`, "Idempotency-Key", "contract-bulk-key"), http.StatusConflict, "idempotency_key_reused")
	if got := countRecords("idempotent-bulk-a@example.test"); got != 1 {
		t.Fatalf("idempotent bulk record count = %d, want 1", got)
	}

	failedSingleKey := "contract-failed-single-key"
	assertError(request(http.MethodPost, "/records", writerToken, idempotentSingleBody, "Idempotency-Key", failedSingleKey), http.StatusConflict, "duplicate_record")
	if res := request(http.MethodPost, "/records", writerToken, `{"name":"Corrected","email":"idempotent-corrected@example.test"}`, "Idempotency-Key", failedSingleKey); res.Code != http.StatusCreated {
		t.Fatalf("retry after failed single create = %d %q, want 201", res.Code, res.Body.String())
	}

	failedBulkKey := "contract-failed-bulk-key"
	assertError(request(http.MethodPost, "/records/bulk", writerToken, `{"records":[{"name":"Duplicate","email":"idempotent-bulk-a@example.test"}]}`, "Idempotency-Key", failedBulkKey), http.StatusConflict, "duplicate_record")
	if res := request(http.MethodPost, "/records/bulk", writerToken, `{"records":[{"name":"Corrected Bulk","email":"idempotent-bulk-corrected@example.test"}]}`, "Idempotency-Key", failedBulkKey); res.Code != http.StatusCreated {
		t.Fatalf("retry after failed bulk create = %d %q, want 201", res.Code, res.Body.String())
	}

	sharedSingleBody := `{"name":"Shared Single","email":"idempotent-shared-single@example.test"}`
	sharedBulkBody := `{"records":[{"name":"Shared Bulk","email":"idempotent-shared-bulk@example.test"}]}`
	if res := request(http.MethodPost, "/records", writerToken, sharedSingleBody, "Idempotency-Key", "contract-shared-key"); res.Code != http.StatusCreated {
		t.Fatalf("shared key single create = %d %q, want 201", res.Code, res.Body.String())
	}
	if res := request(http.MethodPost, "/records/bulk", writerToken, sharedBulkBody, "Idempotency-Key", "contract-shared-key"); res.Code != http.StatusCreated {
		t.Fatalf("shared key bulk create = %d %q, want 201", res.Code, res.Body.String())
	}

	assertError(request(http.MethodPost, "/records", writerToken, idempotentSingleBody, "Idempotency-Key", strings.Repeat("a", records.MaxIdempotencyKeyLength+1)), http.StatusBadRequest, "invalid_idempotency_key")
	assertError(request(http.MethodPost, "/records", writerToken, idempotentSingleBody, "Idempotency-Key", ""), http.StatusBadRequest, "invalid_idempotency_key")
	assertError(request(http.MethodPost, "/records", writerToken, idempotentSingleBody, "Idempotency-Key", "first", "Idempotency-Key", "second"), http.StatusBadRequest, "invalid_idempotency_key")
}
