package auth

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/otisjosh/Joseph-Otitigbe/internal/audit"
	"github.com/otisjosh/Joseph-Otitigbe/internal/observability"
	"github.com/otisjosh/Joseph-Otitigbe/internal/security"
)

type recordedAuthentication struct {
	outcome    string
	reason     string
	requestID  string
	actorKeyID *int64
	identity   string
}

type recordingAuditor struct {
	mu    sync.Mutex
	calls []recordedAuthentication
	err   error
}

func (r *recordingAuditor) RecordAuthentication(_ context.Context, outcome, reason, requestID string, actorKeyID *int64, identity string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	call := recordedAuthentication{outcome: outcome, reason: reason, requestID: requestID, identity: identity}
	if actorKeyID != nil {
		value := *actorKeyID
		call.actorKeyID = &value
	}
	r.calls = append(r.calls, call)
	return r.err
}

func (r *recordingAuditor) recorded() []recordedAuthentication {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]recordedAuthentication(nil), r.calls...)
}

type recordingSink struct {
	mu    sync.Mutex
	calls int
	err   error
}

func (s *recordingSink) RecordAuthentication(context.Context, string, string, string, *int64) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.calls++
	return s.err
}

func (s *recordingSink) count() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.calls
}

func TestBoundedAuthenticationAuditorSamplesPerIdentity(t *testing.T) {
	sink := &recordingSink{}
	auditor := NewBoundedAuthenticationAuditor(sink, time.Minute, 10)
	now := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	auditor.now = func() time.Time { return now }
	record := func(identity string) {
		t.Helper()
		if err := auditor.RecordAuthentication(context.Background(), audit.OutcomeFailure, "invalid_credential", "request", nil, identity); err != nil {
			t.Fatalf("RecordAuthentication() error = %v", err)
		}
	}

	record("source:192.0.2.1")
	now = now.Add(30 * time.Second)
	record("source:192.0.2.1")
	if got := sink.count(); got != 1 {
		t.Fatalf("same identity within interval recorded %d events, want 1", got)
	}

	record("source:192.0.2.2")
	if got := sink.count(); got != 2 {
		t.Fatalf("distinct identity recorded %d events, want 2", got)
	}

	now = now.Add(31 * time.Second)
	record("source:192.0.2.1")
	record("source:192.0.2.2")
	if got := sink.count(); got != 3 {
		t.Fatalf("after interval recorded %d events, want 3", got)
	}
}

func TestBoundedAuthenticationAuditorCapsTrackedIdentities(t *testing.T) {
	sink := &recordingSink{}
	auditor := NewBoundedAuthenticationAuditor(sink, time.Minute, 2)
	now := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	auditor.now = func() time.Time { return now }
	record := func(identity string) {
		t.Helper()
		if err := auditor.RecordAuthentication(context.Background(), audit.OutcomeFailure, "invalid_credential", "request", nil, identity); err != nil {
			t.Fatalf("RecordAuthentication() error = %v", err)
		}
	}

	record("source:192.0.2.1")
	record("source:192.0.2.2")
	record("source:192.0.2.3")
	if got := sink.count(); got != 2 {
		t.Fatalf("full identity table recorded %d events, want 2", got)
	}

	now = now.Add(61 * time.Second)
	record("source:192.0.2.3")
	if got := sink.count(); got != 3 {
		t.Fatalf("expired identities were not pruned: recorded %d events, want 3", got)
	}
}

func TestBoundedAuthenticationAuditorRetriesAfterSinkFailure(t *testing.T) {
	sink := &recordingSink{err: errors.New("audit unavailable")}
	auditor := NewBoundedAuthenticationAuditor(sink, time.Minute, 10)
	if err := auditor.RecordAuthentication(context.Background(), audit.OutcomeSuccess, "", "request", nil, "key:7"); err == nil {
		t.Fatal("RecordAuthentication() error = nil, want sink failure")
	}
	sink.err = nil
	if err := auditor.RecordAuthentication(context.Background(), audit.OutcomeSuccess, "", "request", nil, "key:7"); err != nil {
		t.Fatalf("retry after sink failure error = %v, want nil", err)
	}
	if got := sink.count(); got != 2 {
		t.Fatalf("sink calls = %d, want 2", got)
	}
}

func TestAuthenticationIdentityUsesKeyOrSourceAddress(t *testing.T) {
	keyID := int64(7)
	tests := []struct {
		name       string
		remoteAddr string
		keyID      *int64
		want       string
	}{
		{"key", "192.0.2.1:1234", &keyID, "key:7"},
		{"ipv4", "192.0.2.1:1234", nil, "source:192.0.2.1"},
		{"ipv6", "[2001:db8::1]:443", nil, "source:2001:db8::1"},
		{"no port", "not-an-address", nil, "source:unknown"},
		{"empty", "", nil, "source:unknown"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if got := authenticationIdentity(security.DirectClientIP(test.remoteAddr), test.keyID); got != test.want {
				t.Fatalf("authenticationIdentity() = %q, want %q", got, test.want)
			}
		})
	}
}

func TestMiddlewareRecordsAuthenticationOutcomes(t *testing.T) {
	store := newMemoryKeyStore()
	manager := NewKeyManager(store)
	metadata, token, err := manager.Create(context.Background(), "reader", RoleReader, nil)
	if err != nil {
		t.Fatal(err)
	}
	auditor := &recordingAuditor{}
	handlerCalls := 0
	next := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		handlerCalls++
		w.WriteHeader(http.StatusNoContent)
	})
	logger := slog.New(slog.NewJSONHandler(io.Discard, nil))
	handler := observability.RequestLogging(logger, MiddlewareWithAuditor(store, next, auditor))

	wrongSecret := token[:strings.LastIndex(token, ".")+1] + strings.Repeat("A", 43)
	tests := []struct {
		name          string
		method        string
		path          string
		authorization string
		wantStatus    int
		wantOutcome   string
		wantReason    string
		wantActor     bool
		wantIdentity  string
	}{
		{"missing", http.MethodGet, "/records/1", "", http.StatusUnauthorized, audit.OutcomeFailure, authenticationReasonMissingAuthorization, false, "source:198.51.100.1"},
		{"malformed scheme", http.MethodGet, "/records/1", "Basic abc", http.StatusUnauthorized, audit.OutcomeFailure, authenticationReasonInvalidAuthorization, false, "source:198.51.100.1"},
		{"malformed token", http.MethodGet, "/records/1", "Bearer atlas_bad", http.StatusUnauthorized, audit.OutcomeFailure, authenticationReasonInvalidCredential, false, "source:198.51.100.1"},
		{"wrong secret", http.MethodGet, "/records/1", "Bearer " + wrongSecret, http.StatusUnauthorized, audit.OutcomeFailure, authenticationReasonInvalidCredential, false, "source:198.51.100.1"},
		{"reader denied write", http.MethodPost, "/records", "Bearer " + token, http.StatusForbidden, audit.OutcomeSuccess, "", true, "key:" + itoa(metadata.ID)},
		{"reader may read", http.MethodGet, "/records/1", "Bearer " + token, http.StatusNoContent, audit.OutcomeSuccess, "", true, "key:" + itoa(metadata.ID)},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			before := len(auditor.recorded())
			req := httptest.NewRequest(test.method, test.path, nil)
			req.RemoteAddr = "198.51.100.1:4321"
			if test.authorization != "" {
				req.Header.Set("Authorization", test.authorization)
			}
			res := httptest.NewRecorder()
			handler.ServeHTTP(res, req)
			if res.Code != test.wantStatus {
				t.Fatalf("status = %d, want %d: %s", res.Code, test.wantStatus, res.Body)
			}
			calls := auditor.recorded()
			if len(calls) != before+1 {
				t.Fatalf("auditor calls = %d, want %d", len(calls), before+1)
			}
			call := calls[len(calls)-1]
			if call.outcome != test.wantOutcome || call.reason != test.wantReason {
				t.Fatalf("audited outcome/reason = %q/%q, want %q/%q", call.outcome, call.reason, test.wantOutcome, test.wantReason)
			}
			if call.identity != test.wantIdentity {
				t.Fatalf("audited identity = %q, want %q", call.identity, test.wantIdentity)
			}
			if (call.actorKeyID != nil) != test.wantActor {
				t.Fatalf("audited actor = %v, want present=%t", call.actorKeyID, test.wantActor)
			}
			if test.wantActor && *call.actorKeyID != metadata.ID {
				t.Fatalf("audited actor = %d, want %d", *call.actorKeyID, metadata.ID)
			}
			if call.requestID == "" || call.requestID != res.Header().Get(observability.RequestIDHeader) {
				t.Fatalf("audited request ID = %q, response header = %q", call.requestID, res.Header().Get(observability.RequestIDHeader))
			}
		})
	}
	if handlerCalls != 1 {
		t.Fatalf("protected handler calls = %d, want 1", handlerCalls)
	}
}

func TestMiddlewareReturnsUnavailableWhenAuthenticationAuditFails(t *testing.T) {
	store := newMemoryKeyStore()
	manager := NewKeyManager(store)
	_, token, err := manager.Create(context.Background(), "reader", RoleReader, nil)
	if err != nil {
		t.Fatal(err)
	}
	auditor := &recordingAuditor{err: errors.New("audit unavailable")}
	handlerCalls := 0
	handler := MiddlewareWithAuditor(store, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		handlerCalls++
		w.WriteHeader(http.StatusNoContent)
	}), auditor)

	for _, authorization := range []string{"", "Bearer " + token} {
		req := httptest.NewRequest(http.MethodGet, "/records/1", nil)
		if authorization != "" {
			req.Header.Set("Authorization", authorization)
		}
		res := httptest.NewRecorder()
		handler.ServeHTTP(res, req)
		if res.Code != http.StatusServiceUnavailable || !strings.Contains(res.Body.String(), "authentication_unavailable") {
			t.Fatalf("audit failure response = %d %q, want 503 authentication_unavailable", res.Code, res.Body.String())
		}
	}
	if handlerCalls != 0 {
		t.Fatalf("protected handler calls = %d, want 0", handlerCalls)
	}
}

func TestMiddlewareDoesNotAuditPublicOrUnprotectedPaths(t *testing.T) {
	store := newMemoryKeyStore()
	auditor := &recordingAuditor{}
	handler := MiddlewareWithAuditor(store, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}), auditor)
	for _, path := range []string{"/healthz", "/readyz", "/unmatched"} {
		res := httptest.NewRecorder()
		handler.ServeHTTP(res, httptest.NewRequest(http.MethodGet, path, nil))
		if res.Code != http.StatusNoContent {
			t.Fatalf("%s status = %d, want 204", path, res.Code)
		}
	}
	if calls := auditor.recorded(); len(calls) != 0 {
		t.Fatalf("auditor calls = %d, want 0", len(calls))
	}
}

func itoa(value int64) string {
	return strconv.FormatInt(value, 10)
}
