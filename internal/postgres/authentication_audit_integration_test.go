package postgres

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/otisjosh/Joseph-Otitigbe/internal/audit"
	"github.com/otisjosh/Joseph-Otitigbe/internal/auth"
	"github.com/otisjosh/Joseph-Otitigbe/internal/observability"
)

func TestAuthenticationAuditRecordsBoundedOutcomesWithoutSecrets(t *testing.T) {
	pool := isolatedPool(t)
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	manager := auth.NewKeyManager(NewKeyStore(pool))
	admin, adminToken, err := manager.Create(ctx, fmt.Sprintf("auth-audit-admin-%d", time.Now().UnixNano()), auth.RoleAdmin, nil)
	if err != nil {
		t.Fatalf("create admin: %v", err)
	}

	auditor := auth.NewBoundedAuthenticationAuditor(NewAuditStore(pool), time.Nanosecond, 1000)
	logger := slog.New(slog.NewJSONHandler(io.Discard, nil))
	handler := observability.RequestLogging(logger, auth.MiddlewareWithAuditor(NewKeyStore(pool), http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}), auditor))

	wrongSecret := adminToken[:strings.LastIndex(adminToken, ".")+1] + strings.Repeat("A", 43)
	request := func(remoteAddr, authorization string) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(http.MethodGet, "/records/1", nil)
		req.RemoteAddr = remoteAddr
		if authorization != "" {
			req.Header.Set("Authorization", authorization)
		}
		res := httptest.NewRecorder()
		handler.ServeHTTP(res, req)
		return res
	}

	success := request("198.51.100.10:1000", "Bearer "+adminToken)
	missing := request("198.51.100.11:1000", "")
	malformed := request("198.51.100.12:1000", "Bearer atlas_bad")
	wrong := request("198.51.100.13:1000", "Bearer "+wrongSecret)
	if success.Code != http.StatusNoContent || missing.Code != http.StatusUnauthorized || malformed.Code != http.StatusUnauthorized || wrong.Code != http.StatusUnauthorized {
		t.Fatalf("statuses = success:%d missing:%d malformed:%d wrong:%d", success.Code, missing.Code, malformed.Code, wrong.Code)
	}

	events, err := NewAuditStore(pool).ListEvents(ctx, audit.ListOptions{Limit: 500})
	if err != nil {
		t.Fatalf("ListEvents(): %v", err)
	}
	var successes, failures []audit.Event
	for _, event := range events {
		if event.Action != audit.ActionAuthenticationAttempt {
			continue
		}
		if event.Outcome == audit.OutcomeSuccess {
			successes = append(successes, event)
		} else {
			failures = append(failures, event)
		}
	}
	if len(successes) != 1 || len(failures) != 3 {
		t.Fatalf("authentication events = successes:%d failures:%d, want 1 and 3", len(successes), len(failures))
	}

	successEvent := successes[0]
	if successEvent.ActorKeyID == nil || *successEvent.ActorKeyID != admin.ID {
		t.Fatalf("success actor = %v, want %d", successEvent.ActorKeyID, admin.ID)
	}
	if successEvent.ResourceID == nil || *successEvent.ResourceID != admin.ID {
		t.Fatalf("success resource = %v, want %d", successEvent.ResourceID, admin.ID)
	}
	if successEvent.RequestID == "" || successEvent.RequestID != success.Header().Get(observability.RequestIDHeader) {
		t.Fatalf("success request ID = %q, response header = %q", successEvent.RequestID, success.Header().Get(observability.RequestIDHeader))
	}
	if len(successEvent.Details) != 0 {
		t.Fatalf("success details = %v, want empty", successEvent.Details)
	}

	wantReasons := map[string]string{
		missing.Header().Get(observability.RequestIDHeader):   "missing_authorization",
		malformed.Header().Get(observability.RequestIDHeader): "invalid_credential",
		wrong.Header().Get(observability.RequestIDHeader):     "invalid_credential",
	}
	for _, event := range failures {
		if event.ActorKeyID != nil || event.ResourceID != nil {
			t.Fatalf("failure event actor/resource = %v/%v, want nil", event.ActorKeyID, event.ResourceID)
		}
		reason, ok := wantReasons[event.RequestID]
		if !ok {
			t.Fatalf("failure request ID %q does not match a request", event.RequestID)
		}
		if event.Details["reason"] != reason {
			t.Fatalf("failure reason = %q, want %q", event.Details["reason"], reason)
		}
	}

	encoded, err := json.Marshal(events)
	if err != nil {
		t.Fatal(err)
	}
	for _, forbidden := range []string{adminToken, "198.51.100.", "source:", "key:"} {
		if strings.Contains(string(encoded), forbidden) {
			t.Fatalf("audit events contain forbidden client or credential data %q: %s", forbidden, encoded)
		}
	}

	listHandler := auth.Middleware(NewKeyStore(pool), audit.NewHandler(NewAuditStore(pool)))
	listReq := httptest.NewRequest(http.MethodGet, "/audit-logs?limit=500", nil)
	listReq.Header.Set("Authorization", "Bearer "+adminToken)
	listRes := httptest.NewRecorder()
	listHandler.ServeHTTP(listRes, listReq)
	if listRes.Code != http.StatusOK {
		t.Fatalf("GET /audit-logs = %d, want 200", listRes.Code)
	}
	for _, want := range []string{"authentication.attempt", `"outcome":"success"`, `"request_id":"` + successEvent.RequestID + `"`} {
		if !strings.Contains(listRes.Body.String(), want) {
			t.Fatalf("audit page %q missing %q", listRes.Body.String(), want)
		}
	}
}
