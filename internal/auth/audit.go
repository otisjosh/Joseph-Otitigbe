package auth

import (
	"context"
	"net"
	"strconv"
	"sync"
	"time"
)

const (
	DefaultAuthenticationAuditInterval      = time.Minute
	DefaultAuthenticationAuditMaxIdentities = 10000

	authenticationReasonMissingAuthorization = "missing_authorization"
	authenticationReasonInvalidAuthorization = "invalid_authorization"
	authenticationReasonInvalidCredential    = "invalid_credential"
)

// AuthenticationAuditor records authentication outcomes. identity is used only
// by an in-memory sampling gate and must never be persisted.
type AuthenticationAuditor interface {
	RecordAuthentication(ctx context.Context, outcome, reason, requestID string, actorKeyID *int64, identity string) error
}

// AuthenticationAuditSink persists a sampled authentication outcome. It never
// receives client identities.
type AuthenticationAuditSink interface {
	RecordAuthentication(ctx context.Context, outcome, reason, requestID string, actorKeyID *int64) error
}

// BoundedAuthenticationAuditor limits authentication audit writes to one event
// per identity per interval and caps the number of tracked identities.
type BoundedAuthenticationAuditor struct {
	sink          AuthenticationAuditSink
	interval      time.Duration
	maxIdentities int
	now           func() time.Time

	mu       sync.Mutex
	lastSeen map[string]time.Time
}

func NewBoundedAuthenticationAuditor(sink AuthenticationAuditSink, interval time.Duration, maxIdentities int) *BoundedAuthenticationAuditor {
	if interval <= 0 {
		interval = DefaultAuthenticationAuditInterval
	}
	if maxIdentities <= 0 {
		maxIdentities = DefaultAuthenticationAuditMaxIdentities
	}
	return &BoundedAuthenticationAuditor{
		sink:          sink,
		interval:      interval,
		maxIdentities: maxIdentities,
		now:           time.Now,
		lastSeen:      make(map[string]time.Time),
	}
}

func (a *BoundedAuthenticationAuditor) RecordAuthentication(ctx context.Context, outcome, reason, requestID string, actorKeyID *int64, identity string) error {
	if a == nil || a.sink == nil {
		return nil
	}
	allowed, recordedAt := a.allow(identity)
	if !allowed {
		return nil
	}
	if err := a.sink.RecordAuthentication(ctx, outcome, reason, requestID, actorKeyID); err != nil {
		a.forget(identity, recordedAt)
		return err
	}
	return nil
}

func (a *BoundedAuthenticationAuditor) allow(identity string) (bool, time.Time) {
	identity = normalizedIdentity(identity)
	now := a.now()
	a.mu.Lock()
	defer a.mu.Unlock()
	if last, ok := a.lastSeen[identity]; ok {
		if now.Sub(last) < a.interval {
			return false, time.Time{}
		}
		a.lastSeen[identity] = now
		return true, now
	}
	if len(a.lastSeen) >= a.maxIdentities {
		for key, last := range a.lastSeen {
			if now.Sub(last) >= a.interval {
				delete(a.lastSeen, key)
			}
		}
		if len(a.lastSeen) >= a.maxIdentities {
			return false, time.Time{}
		}
	}
	a.lastSeen[identity] = now
	return true, now
}

func (a *BoundedAuthenticationAuditor) forget(identity string, recordedAt time.Time) {
	identity = normalizedIdentity(identity)
	a.mu.Lock()
	defer a.mu.Unlock()
	if last, ok := a.lastSeen[identity]; ok && last.Equal(recordedAt) {
		delete(a.lastSeen, identity)
	}
}

func normalizedIdentity(identity string) string {
	if identity == "" {
		return "unknown"
	}
	return identity
}

func authenticationIdentity(remoteAddr string, actorKeyID *int64) string {
	if actorKeyID != nil {
		return "key:" + strconv.FormatInt(*actorKeyID, 10)
	}
	host := remoteAddr
	if parsed, _, err := net.SplitHostPort(remoteAddr); err == nil {
		host = parsed
	}
	if host == "" {
		host = "unknown"
	}
	return "source:" + host
}
