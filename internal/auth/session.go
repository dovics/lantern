package auth

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"time"

	"github.com/dovics/lantern/internal/store"
)

// DefaultSessionTTL is the default login session lifetime (30 days).
const DefaultSessionTTL = 720 * time.Hour

// SessionTokenBytes is the raw entropy of a session token (32 bytes).
const SessionTokenBytes = 32

// ErrSessionInvalid is returned when a session token is unknown or expired.
var ErrSessionInvalid = errors.New("auth: invalid session")

// GenerateToken returns a new random token (base64url, no padding) and its
// hex SHA-256 hash suitable for storage.
func GenerateToken() (token, hash string, err error) {
	buf := make([]byte, SessionTokenBytes)
	if _, err := rand.Read(buf); err != nil {
		return "", "", fmt.Errorf("auth: generate token: %w", err)
	}
	token = base64.RawURLEncoding.EncodeToString(buf)
	return token, HashToken(token), nil
}

// HashToken returns hex(SHA-256(token)).
func HashToken(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

// SessionManager creates and validates login sessions backed by the store.
type SessionManager struct {
	store *store.Store
	ttl   time.Duration
	now   func() time.Time
}

// NewSessionManager returns a session manager with the given TTL (defaults to
// DefaultSessionTTL when ttl <= 0).
func NewSessionManager(st *store.Store, ttl time.Duration) *SessionManager {
	if ttl <= 0 {
		ttl = DefaultSessionTTL
	}
	return &SessionManager{store: st, ttl: ttl, now: time.Now}
}

// SetClock overrides the clock (tests).
func (m *SessionManager) SetClock(now func() time.Time) { m.now = now }

// TTL returns the configured session lifetime.
func (m *SessionManager) TTL() time.Duration { return m.ttl }

// Create issues a new session token and persists its hash.
func (m *SessionManager) Create(ctx context.Context) (token string, expiresAt time.Time, err error) {
	token, hash, err := GenerateToken()
	if err != nil {
		return "", time.Time{}, err
	}
	now := m.now()
	exp := now.Add(m.ttl)
	if _, err := m.store.CreateAuthSession(ctx, hash, now.Unix(), exp.Unix()); err != nil {
		return "", time.Time{}, err
	}
	return token, exp, nil
}

// Validate checks token and applies sliding renewal: last_seen_at is updated
// on every use, and when less than half the TTL remains expires_at is pushed
// out to now+TTL. Expired sessions are deleted and reported invalid.
func (m *SessionManager) Validate(ctx context.Context, token string) (store.AuthSession, error) {
	if token == "" {
		return store.AuthSession{}, ErrSessionInvalid
	}
	hash := HashToken(token)
	sess, err := m.store.GetAuthSession(ctx, hash)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return store.AuthSession{}, ErrSessionInvalid
		}
		return store.AuthSession{}, err
	}
	now := m.now()
	nowUnix := now.Unix()
	if nowUnix >= sess.ExpiresAt {
		_ = m.store.DeleteAuthSession(ctx, sess.ID)
		return store.AuthSession{}, ErrSessionInvalid
	}
	newExp := int64(0)
	if nowUnix > sess.ExpiresAt-int64(m.ttl/time.Second)/2 {
		newExp = now.Add(m.ttl).Unix()
	}
	if err := m.store.TouchAuthSession(ctx, sess.ID, nowUnix, newExp); err != nil {
		return store.AuthSession{}, err
	}
	sess.LastSeenAt = nowUnix
	if newExp > 0 {
		sess.ExpiresAt = newExp
	}
	return sess, nil
}

// Revoke deletes the session for token (no error when it does not exist).
func (m *SessionManager) Revoke(ctx context.Context, token string) error {
	if token == "" {
		return nil
	}
	return m.store.DeleteAuthSessionByHash(ctx, HashToken(token))
}

// RevokeOtherThan deletes every session except the one for keepToken.
func (m *SessionManager) RevokeOtherThan(ctx context.Context, keepToken string) error {
	if keepToken == "" {
		return m.store.DeleteOtherAuthSessions(ctx, 0)
	}
	sess, err := m.store.GetAuthSession(ctx, HashToken(keepToken))
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return m.store.DeleteOtherAuthSessions(ctx, 0)
		}
		return err
	}
	return m.store.DeleteOtherAuthSessions(ctx, sess.ID)
}
