package webhooks

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/url"
	"strings"
	"testing"
	"time"
)

func TestValidateEndpointInput(t *testing.T) {
	tests := []struct {
		name       string
		rawName    string
		rawURL     string
		events     []string
		wantName   string
		wantEvents []string
		wantErr    error
	}{
		{
			name:       "valid",
			rawName:    "  Billing  ",
			rawURL:     " https://example.com/hooks/billing ",
			events:     []string{EventRecordCreated},
			wantName:   "Billing",
			wantEvents: []string{EventRecordCreated},
		},
		{
			name:       "deduplicates events",
			rawName:    "Billing",
			rawURL:     "https://example.com/hooks",
			events:     []string{EventRecordCreated, EventRecordCreated},
			wantName:   "Billing",
			wantEvents: []string{EventRecordCreated},
		},
		{
			name:       "all supported events",
			rawName:    "Billing",
			rawURL:     "https://example.com/hooks",
			events:     []string{EventRecordCreated, EventRecordUpdated, EventRecordDeleted},
			wantName:   "Billing",
			wantEvents: []string{EventRecordCreated, EventRecordUpdated, EventRecordDeleted},
		},
		{name: "empty name", rawURL: "https://example.com", events: []string{EventRecordCreated}, wantErr: ErrInvalidEndpoint},
		{name: "empty url", rawName: "Billing", events: []string{EventRecordCreated}, wantErr: ErrInvalidEndpoint},
		{name: "bad scheme", rawName: "Billing", rawURL: "ftp://example.com", events: []string{EventRecordCreated}, wantErr: ErrInvalidEndpoint},
		{name: "userinfo", rawName: "Billing", rawURL: "https://user:pass@example.com", events: []string{EventRecordCreated}, wantErr: ErrInvalidEndpoint},
		{name: "fragment", rawName: "Billing", rawURL: "https://example.com/#fragment", events: []string{EventRecordCreated}, wantErr: ErrInvalidEndpoint},
		{name: "no events", rawName: "Billing", rawURL: "https://example.com", wantErr: ErrInvalidEventType},
		{name: "unsupported event", rawName: "Billing", rawURL: "https://example.com", events: []string{"record.archived"}, wantErr: ErrInvalidEventType},
		{name: "long name", rawName: strings.Repeat("a", MaxNameLength+1), rawURL: "https://example.com", events: []string{EventRecordCreated}, wantErr: ErrInvalidEndpoint},
		{name: "long url", rawName: "Billing", rawURL: "https://example.com/" + strings.Repeat("a", MaxURLLength), events: []string{EventRecordCreated}, wantErr: ErrInvalidEndpoint},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			name, target, events, err := ValidateEndpointInput(test.rawName, test.rawURL, test.events)
			if !errors.Is(err, test.wantErr) {
				t.Fatalf("ValidateEndpointInput() error = %v, want %v", err, test.wantErr)
			}
			if test.wantErr != nil {
				return
			}
			if name != test.wantName {
				t.Fatalf("name = %q, want %q", name, test.wantName)
			}
			if target == nil || target.Scheme == "" || target.Host == "" {
				t.Fatalf("target = %+v, want an absolute URL", target)
			}
			if len(events) != len(test.wantEvents) {
				t.Fatalf("events = %v, want %v", events, test.wantEvents)
			}
			for i := range events {
				if events[i] != test.wantEvents[i] {
					t.Fatalf("events = %v, want %v", events, test.wantEvents)
				}
			}
		})
	}
}

func TestValidateEndpointUpdate(t *testing.T) {
	name := "  Billing  "
	rawURL := " https://example.com/hooks "
	events := []string{EventRecordCreated, EventRecordCreated}
	active := false
	update, target, err := ValidateEndpointUpdate(EndpointUpdate{
		Name:       &name,
		URL:        &rawURL,
		EventTypes: events,
		Active:     &active,
	})
	if err != nil {
		t.Fatalf("ValidateEndpointUpdate() error = %v", err)
	}
	if update.Name == nil || *update.Name != "Billing" {
		t.Fatalf("validated name = %v, want Billing", update.Name)
	}
	if target == nil || target.Host != "example.com" {
		t.Fatalf("target = %+v, want example.com", target)
	}
	if update.URL == nil || *update.URL != "https://example.com/hooks" {
		t.Fatalf("validated URL = %v, want normalized URL", update.URL)
	}
	if len(update.EventTypes) != 1 || update.EventTypes[0] != EventRecordCreated {
		t.Fatalf("validated events = %v, want one deduplicated event", update.EventTypes)
	}
	if update.Active == nil || *update.Active {
		t.Fatalf("validated active = %v, want false", update.Active)
	}

	if _, _, err := ValidateEndpointUpdate(EndpointUpdate{}); !errors.Is(err, ErrInvalidEndpoint) {
		t.Fatalf("empty update error = %v, want ErrInvalidEndpoint", err)
	}
	empty := ""
	if _, _, err := ValidateEndpointUpdate(EndpointUpdate{Name: &empty}); !errors.Is(err, ErrInvalidEndpoint) {
		t.Fatalf("empty name error = %v, want ErrInvalidEndpoint", err)
	}
	badURL := "ftp://example.com"
	if _, _, err := ValidateEndpointUpdate(EndpointUpdate{URL: &badURL}); !errors.Is(err, ErrInvalidEndpoint) {
		t.Fatalf("bad URL error = %v, want ErrInvalidEndpoint", err)
	}
	badEvents := []string{"record.archived"}
	if _, _, err := ValidateEndpointUpdate(EndpointUpdate{EventTypes: badEvents}); !errors.Is(err, ErrInvalidEventType) {
		t.Fatalf("bad events error = %v, want ErrInvalidEventType", err)
	}
}

func TestSignIsStableAndDetectsTampering(t *testing.T) {
	secret := "top-secret"
	timestamp := time.Unix(1700000000, 0)
	body := []byte(`{"hello":"world"}`)
	signature := Sign(secret, timestamp, body)

	mac := hmac.New(sha256.New, []byte(secret))
	_, _ = mac.Write([]byte("1700000000."))
	_, _ = mac.Write(body)
	want := "sha256=" + hex.EncodeToString(mac.Sum(nil))
	if signature != want {
		t.Fatalf("Sign() = %q, want %q", signature, want)
	}
	if Sign(secret, timestamp, []byte(`{"hello":"tampered"}`)) == signature {
		t.Fatal("Sign() did not change after body tampering")
	}
	if Sign("other-secret", timestamp, body) == signature {
		t.Fatal("Sign() did not change after secret change")
	}
	if Sign(secret, timestamp.Add(time.Second), body) == signature {
		t.Fatal("Sign() did not change after timestamp change")
	}
}

func TestRetryDelay(t *testing.T) {
	tests := []struct {
		attempt int
		want    time.Duration
	}{
		{attempt: 0, want: 10 * time.Second},
		{attempt: 1, want: 10 * time.Second},
		{attempt: 2, want: 20 * time.Second},
		{attempt: 3, want: 40 * time.Second},
		{attempt: 4, want: 80 * time.Second},
		{attempt: 10, want: time.Hour},
		{attempt: 100, want: time.Hour},
	}
	for _, test := range tests {
		if got := RetryDelay(test.attempt); got != test.want {
			t.Fatalf("RetryDelay(%d) = %v, want %v", test.attempt, got, test.want)
		}
	}
}

func TestGenerateSecretAndEventID(t *testing.T) {
	secret, err := GenerateSecret()
	if err != nil {
		t.Fatalf("GenerateSecret() error = %v", err)
	}
	if len(secret) != 43 {
		t.Fatalf("secret length = %d, want 43", len(secret))
	}
	otherSecret, err := GenerateSecret()
	if err != nil || otherSecret == secret {
		t.Fatalf("GenerateSecret() did not produce a fresh secret: %q, %v", otherSecret, err)
	}

	eventID, err := NewEventID()
	if err != nil {
		t.Fatalf("NewEventID() error = %v", err)
	}
	if len(eventID) != 32 {
		t.Fatalf("event ID length = %d, want 32", len(eventID))
	}
	otherEventID, err := NewEventID()
	if err != nil || otherEventID == eventID {
		t.Fatalf("NewEventID() did not produce a fresh ID: %q, %v", otherEventID, err)
	}
}

func TestValidatePublicURLRejectsBlockedDestinations(t *testing.T) {
	blocked := []string{
		"http://127.0.0.1",
		"http://10.0.0.1",
		"http://192.168.1.1",
		"http://169.254.1.1",
		"http://0.0.0.0",
		"http://0.1.2.3",
		"http://100.64.0.1",
		"http://192.0.2.1",
		"http://198.18.0.1",
		"http://198.51.100.1",
		"http://203.0.113.1",
		"http://240.0.0.1",
		"http://[::1]",
		"http://[fe80::1]",
	}
	for _, raw := range blocked {
		target, err := url.Parse(raw)
		if err != nil {
			t.Fatalf("parse %q: %v", raw, err)
		}
		if err := ValidatePublicURL(context.Background(), target); !errors.Is(err, ErrBlockedDestination) {
			t.Fatalf("ValidatePublicURL(%q) error = %v, want ErrBlockedDestination", raw, err)
		}
	}
	for _, raw := range []string{"https://8.8.8.8", "http://[2001:4860:4860::8888]"} {
		target, err := url.Parse(raw)
		if err != nil {
			t.Fatalf("parse %q: %v", raw, err)
		}
		if err := ValidatePublicURL(context.Background(), target); err != nil {
			t.Fatalf("ValidatePublicURL(%q) error = %v, want nil", raw, err)
		}
	}
	if err := ValidatePublicURL(context.Background(), nil); !errors.Is(err, ErrBlockedDestination) {
		t.Fatalf("ValidatePublicURL(nil) error = %v, want ErrBlockedDestination", err)
	}
}

func TestNewRecordCreatedEvent(t *testing.T) {
	createdAt := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	event, payload, err := NewRecordCreatedEvent(42, "Ada Lovelace", "ada@example.com", createdAt)
	if err != nil {
		t.Fatalf("NewRecordCreatedEvent() error = %v", err)
	}
	if event.Type != EventRecordCreated || event.ID == "" {
		t.Fatalf("event = %+v, want a record.created event with an ID", event)
	}
	var decoded struct {
		ID        string         `json:"id"`
		Type      string         `json:"type"`
		CreatedAt time.Time      `json:"created_at"`
		Data      map[string]any `json:"data"`
	}
	if err := json.Unmarshal(payload, &decoded); err != nil {
		t.Fatalf("decode payload: %v", err)
	}
	if decoded.ID != event.ID || decoded.Type != EventRecordCreated || decoded.CreatedAt.IsZero() {
		t.Fatalf("decoded payload = %+v, want matching event metadata", decoded)
	}
	if decoded.Data["id"] != float64(42) || decoded.Data["name"] != "Ada Lovelace" || decoded.Data["email"] != "ada@example.com" {
		t.Fatalf("decoded data = %+v, want record fields", decoded.Data)
	}
	if decoded.Data["created_at"] != createdAt.Format(time.RFC3339Nano) {
		t.Fatalf("decoded created_at = %v, want %v", decoded.Data["created_at"], createdAt.Format(time.RFC3339Nano))
	}
	if decoded.Data["updated_at"] != createdAt.Format(time.RFC3339Nano) {
		t.Fatalf("decoded updated_at = %v, want %v", decoded.Data["updated_at"], createdAt.Format(time.RFC3339Nano))
	}
}

func TestNewRecordMutationEvents(t *testing.T) {
	createdAt := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	updatedAt := createdAt.Add(time.Hour)
	builders := map[string]func() (Event, []byte, error){
		EventRecordUpdated: func() (Event, []byte, error) {
			return NewRecordUpdatedEvent(42, "Ada Lovelace", "ada@example.com", createdAt, updatedAt)
		},
		EventRecordDeleted: func() (Event, []byte, error) {
			return NewRecordDeletedEvent(42, "Ada Lovelace", "ada@example.com", createdAt, updatedAt)
		},
	}
	for eventType, build := range builders {
		event, payload, err := build()
		if err != nil {
			t.Fatalf("build %q event error = %v", eventType, err)
		}
		if event.Type != eventType || event.ID == "" {
			t.Fatalf("event = %+v, want a %s event with an ID", event, eventType)
		}
		var decoded struct {
			Type string         `json:"type"`
			Data map[string]any `json:"data"`
		}
		if err := json.Unmarshal(payload, &decoded); err != nil {
			t.Fatalf("decode payload: %v", err)
		}
		if decoded.Type != eventType || decoded.Data["updated_at"] != updatedAt.Format(time.RFC3339Nano) {
			t.Fatalf("decoded payload = %+v, want %s with updated_at", decoded, eventType)
		}
	}
	if _, _, err := NewRecordEvent("record.archived", 42, "Ada", "ada@example.com", createdAt, updatedAt); !errors.Is(err, ErrInvalidEventType) {
		t.Fatalf("unsupported event error = %v, want ErrInvalidEventType", err)
	}
}

func TestSupportedEventTypes(t *testing.T) {
	eventTypes := SupportedEventTypes()
	if len(eventTypes) != 3 {
		t.Fatalf("SupportedEventTypes() = %v, want three event types", eventTypes)
	}
	for _, eventType := range eventTypes {
		if !IsSupportedEventType(eventType) {
			t.Fatalf("IsSupportedEventType(%q) = false, want true", eventType)
		}
	}
}
