package webhooks

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"time"
	"unicode/utf8"
)

const (
	EventRecordCreated = "record.created"
	EventRecordUpdated = "record.updated"
	EventRecordDeleted = "record.deleted"

	DefaultDeliveryLimit = 50
	MaxDeliveryLimit     = 200
	MaxEventTypes        = 20
	MaxNameLength        = 100
	MaxURLLength         = 2048
	MaxAttempts          = 5

	HeaderEvent     = "X-Atlas-Event"
	HeaderDelivery  = "X-Atlas-Delivery"
	HeaderTimestamp = "X-Atlas-Timestamp"
	HeaderSignature = "X-Atlas-Signature"
	UserAgent       = "Atlas-Webhooks/1.0"
)

var (
	ErrInvalidEndpoint       = errors.New("invalid webhook endpoint")
	ErrInvalidEventType      = errors.New("unsupported webhook event type")
	ErrNotFound              = errors.New("webhook endpoint not found")
	ErrDeliveryNotFound      = errors.New("webhook delivery not found")
	ErrDeliveryNotReplayable = errors.New("webhook delivery is not replayable")
	ErrEndpointInactive      = errors.New("webhook endpoint is inactive")
	ErrUnavailable           = errors.New("webhook storage unavailable")
	ErrClaimLost             = errors.New("webhook delivery claim is no longer valid")
)

var supportedEventTypes = map[string]struct{}{
	EventRecordCreated: {},
	EventRecordUpdated: {},
	EventRecordDeleted: {},
}

type Endpoint struct {
	ID             int64     `json:"id"`
	Name           string    `json:"name"`
	URL            string    `json:"url"`
	EventTypes     []string  `json:"event_types"`
	Active         bool      `json:"active"`
	CreatedAt      time.Time `json:"created_at"`
	UpdatedAt      time.Time `json:"updated_at"`
	CreatedByKeyID *int64    `json:"created_by_key_id,omitempty"`
}

type EndpointUpdate struct {
	Name       *string
	URL        *string
	EventTypes []string
	Active     *bool
}

type EndpointWithSecret struct {
	Endpoint
	Secret string `json:"secret"`
}

type Delivery struct {
	ID            int64      `json:"id"`
	EndpointID    int64      `json:"endpoint_id"`
	EventID       string     `json:"event_id"`
	EventType     string     `json:"event_type"`
	Status        string     `json:"status"`
	Attempts      int        `json:"attempts"`
	NextAttemptAt time.Time  `json:"next_attempt_at"`
	LastError     *string    `json:"last_error"`
	CreatedAt     time.Time  `json:"created_at"`
	UpdatedAt     time.Time  `json:"updated_at"`
	DeliveredAt   *time.Time `json:"delivered_at"`
}

type DeliveryJob struct {
	Delivery
	URL        string
	Secret     string
	Payload    []byte
	ClaimToken string
}

type Event struct {
	ID        string    `json:"id"`
	Type      string    `json:"type"`
	CreatedAt time.Time `json:"created_at"`
	Data      any       `json:"data"`
}

type RecordEventData struct {
	ID        int64     `json:"id"`
	Name      string    `json:"name"`
	Email     string    `json:"email"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
}

type Store interface {
	CreateEndpoint(ctx context.Context, endpoint Endpoint, secret string) (Endpoint, error)
	ListEndpoints(ctx context.Context) ([]Endpoint, error)
	GetEndpoint(ctx context.Context, id int64) (Endpoint, error)
	UpdateEndpoint(ctx context.Context, id int64, update EndpointUpdate, actorID *int64) (Endpoint, error)
	RotateEndpointSecret(ctx context.Context, id int64, secret string, actorID *int64) (Endpoint, error)
	DeleteEndpoint(ctx context.Context, id int64, actorID *int64) (Endpoint, error)
	ListDeliveries(ctx context.Context, endpointID int64, limit int) ([]Delivery, error)
	ReplayDelivery(ctx context.Context, endpointID, deliveryID int64) (Delivery, error)
	ClaimDeliveries(ctx context.Context, limit int, lease time.Duration) ([]DeliveryJob, error)
	CompleteDelivery(ctx context.Context, id int64, claimToken string) error
	FailDelivery(ctx context.Context, id int64, claimToken string, nextAttempt time.Time, lastError string, final bool) error
}

type URLValidator func(context.Context, *url.URL) error

func IsSupportedEventType(eventType string) bool {
	_, ok := supportedEventTypes[eventType]
	return ok
}

func SupportedEventTypes() []string {
	return []string{EventRecordCreated, EventRecordUpdated, EventRecordDeleted}
}

func ValidateEndpointInput(name, rawURL string, eventTypes []string) (string, *url.URL, []string, error) {
	name, err := ValidateEndpointName(name)
	if err != nil {
		return "", nil, nil, err
	}
	parsed, err := ValidateEndpointURL(rawURL)
	if err != nil {
		return "", nil, nil, err
	}
	normalized, err := NormalizeEventTypes(eventTypes)
	if err != nil {
		return "", nil, nil, err
	}
	return name, parsed, normalized, nil
}

func ValidateEndpointUpdate(update EndpointUpdate) (EndpointUpdate, *url.URL, error) {
	if update.Name == nil && update.URL == nil && update.EventTypes == nil && update.Active == nil {
		return EndpointUpdate{}, nil, ErrInvalidEndpoint
	}
	validated := EndpointUpdate{Active: update.Active}
	if update.Name != nil {
		name, err := ValidateEndpointName(*update.Name)
		if err != nil {
			return EndpointUpdate{}, nil, err
		}
		validated.Name = &name
	}
	var target *url.URL
	if update.URL != nil {
		parsed, err := ValidateEndpointURL(*update.URL)
		if err != nil {
			return EndpointUpdate{}, nil, err
		}
		normalized := parsed.String()
		validated.URL = &normalized
		target = parsed
	}
	if update.EventTypes != nil {
		normalized, err := NormalizeEventTypes(update.EventTypes)
		if err != nil {
			return EndpointUpdate{}, nil, err
		}
		validated.EventTypes = normalized
	}
	return validated, target, nil
}

func ValidateEndpointName(name string) (string, error) {
	name = strings.TrimSpace(name)
	if name == "" || utf8.RuneCountInString(name) > MaxNameLength {
		return "", ErrInvalidEndpoint
	}
	return name, nil
}

func ValidateEndpointURL(rawURL string) (*url.URL, error) {
	rawURL = strings.TrimSpace(rawURL)
	if rawURL == "" || len(rawURL) > MaxURLLength {
		return nil, ErrInvalidEndpoint
	}
	parsed, err := url.Parse(rawURL)
	if err != nil || parsed.Host == "" || parsed.User != nil || parsed.Fragment != "" {
		return nil, ErrInvalidEndpoint
	}
	if parsed.Scheme != "http" && parsed.Scheme != "https" {
		return nil, ErrInvalidEndpoint
	}
	if parsed.Hostname() == "" {
		return nil, ErrInvalidEndpoint
	}
	return parsed, nil
}

func NormalizeEventTypes(eventTypes []string) ([]string, error) {
	if len(eventTypes) == 0 || len(eventTypes) > MaxEventTypes {
		return nil, ErrInvalidEventType
	}
	seen := make(map[string]bool, len(eventTypes))
	normalized := make([]string, 0, len(eventTypes))
	for _, eventType := range eventTypes {
		eventType = strings.TrimSpace(eventType)
		if !IsSupportedEventType(eventType) {
			return nil, ErrInvalidEventType
		}
		if seen[eventType] {
			continue
		}
		seen[eventType] = true
		normalized = append(normalized, eventType)
	}
	if len(normalized) == 0 {
		return nil, ErrInvalidEventType
	}
	return normalized, nil
}

func NewEventID() (string, error) {
	var raw [16]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", err
	}
	return hex.EncodeToString(raw[:]), nil
}

func GenerateSecret() (string, error) {
	var raw [32]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(raw[:]), nil
}

func Sign(secret string, timestamp time.Time, body []byte) string {
	mac := hmac.New(sha256.New, []byte(secret))
	_, _ = fmt.Fprintf(mac, "%d.", timestamp.Unix())
	_, _ = mac.Write(body)
	return "sha256=" + hex.EncodeToString(mac.Sum(nil))
}

func RetryDelay(attempt int) time.Duration {
	if attempt < 1 {
		attempt = 1
	}
	delay := 10 * time.Second << (attempt - 1)
	if delay > time.Hour || delay <= 0 {
		return time.Hour
	}
	return delay
}

func NewRecordEvent(eventType string, recordID int64, name, email string, createdAt, updatedAt time.Time) (Event, []byte, error) {
	if !IsSupportedEventType(eventType) {
		return Event{}, nil, ErrInvalidEventType
	}
	eventID, err := NewEventID()
	if err != nil {
		return Event{}, nil, err
	}
	event := Event{
		ID:        eventID,
		Type:      eventType,
		CreatedAt: time.Now().UTC(),
		Data: RecordEventData{
			ID:        recordID,
			Name:      name,
			Email:     email,
			CreatedAt: createdAt.UTC(),
			UpdatedAt: updatedAt.UTC(),
		},
	}
	payload, err := json.Marshal(event)
	if err != nil {
		return Event{}, nil, err
	}
	return event, payload, nil
}

func NewRecordCreatedEvent(recordID int64, name, email string, createdAt time.Time) (Event, []byte, error) {
	return NewRecordEvent(EventRecordCreated, recordID, name, email, createdAt, createdAt)
}

func NewRecordUpdatedEvent(recordID int64, name, email string, createdAt, updatedAt time.Time) (Event, []byte, error) {
	return NewRecordEvent(EventRecordUpdated, recordID, name, email, createdAt, updatedAt)
}

func NewRecordDeletedEvent(recordID int64, name, email string, createdAt, updatedAt time.Time) (Event, []byte, error) {
	return NewRecordEvent(EventRecordDeleted, recordID, name, email, createdAt, updatedAt)
}
