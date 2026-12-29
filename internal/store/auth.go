package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"
)

// AuthUser is the single admin account row (auth_users.id = 1).
type AuthUser struct {
	ID           int64  `json:"id"`
	PasswordHash string `json:"-"`
	KdfSalt      []byte `json:"-"`
	CreatedAt    int64  `json:"created_at"`
	UpdatedAt    int64  `json:"updated_at"`
}

// AuthSession is a login session. Only the hex SHA-256 of the token is stored.
type AuthSession struct {
	ID         int64  `json:"id"`
	TokenHash  string `json:"-"`
	CreatedAt  int64  `json:"created_at"`
	LastSeenAt int64  `json:"last_seen_at"`
	ExpiresAt  int64  `json:"expires_at"`
}

// GetAuthUser loads the admin account. ErrNotFound is returned when no
// account has been set up yet.
func (s *Store) GetAuthUser(ctx context.Context) (AuthUser, error) {
	var u AuthUser
	err := s.db.QueryRowContext(ctx,
		`SELECT id, password_hash, kdf_salt, created_at, updated_at FROM auth_users WHERE id = 1`).
		Scan(&u.ID, &u.PasswordHash, &u.KdfSalt, &u.CreatedAt, &u.UpdatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return AuthUser{}, ErrNotFound
	}
	if err != nil {
		return AuthUser{}, fmt.Errorf("store: get auth user: %w", err)
	}
	return u, nil
}

// CreateAuthUser creates the admin account (id = 1). It fails with an error
// when an account already exists.
func (s *Store) CreateAuthUser(ctx context.Context, passwordHash string, kdfSalt []byte) (AuthUser, error) {
	if passwordHash == "" || len(kdfSalt) == 0 {
		return AuthUser{}, errors.New("store: create auth user: hash and salt are required")
	}
	now := time.Now().Unix()
	if _, err := s.db.ExecContext(ctx,
		`INSERT INTO auth_users (id, password_hash, kdf_salt, created_at, updated_at) VALUES (1, ?, ?, ?, ?)`,
		passwordHash, kdfSalt, now, now); err != nil {
		return AuthUser{}, fmt.Errorf("store: create auth user: %w", err)
	}
	return AuthUser{ID: 1, PasswordHash: passwordHash, KdfSalt: kdfSalt, CreatedAt: now, UpdatedAt: now}, nil
}

// UpdateAuthPassword replaces the admin password hash and KDF salt.
func (s *Store) UpdateAuthPassword(ctx context.Context, passwordHash string, kdfSalt []byte) error {
	if passwordHash == "" || len(kdfSalt) == 0 {
		return errors.New("store: update auth password: hash and salt are required")
	}
	res, err := s.db.ExecContext(ctx,
		`UPDATE auth_users SET password_hash = ?, kdf_salt = ?, updated_at = ? WHERE id = 1`,
		passwordHash, kdfSalt, time.Now().Unix())
	if err != nil {
		return fmt.Errorf("store: update auth password: %w", err)
	}
	return requireAffected(res, "auth user")
}

// CreateAuthSession inserts a session row.
func (s *Store) CreateAuthSession(ctx context.Context, tokenHash string, createdAt, expiresAt int64) (AuthSession, error) {
	if tokenHash == "" {
		return AuthSession{}, errors.New("store: create auth session: empty token hash")
	}
	res, err := s.db.ExecContext(ctx,
		`INSERT INTO auth_sessions (token_hash, created_at, last_seen_at, expires_at) VALUES (?, ?, ?, ?)`,
		tokenHash, createdAt, createdAt, expiresAt)
	if err != nil {
		return AuthSession{}, fmt.Errorf("store: create auth session: %w", err)
	}
	id, err := res.LastInsertId()
	if err != nil {
		return AuthSession{}, fmt.Errorf("store: create auth session: %w", err)
	}
	return AuthSession{ID: id, TokenHash: tokenHash, CreatedAt: createdAt, LastSeenAt: createdAt, ExpiresAt: expiresAt}, nil
}

// GetAuthSession loads a session by token hash.
func (s *Store) GetAuthSession(ctx context.Context, tokenHash string) (AuthSession, error) {
	var sess AuthSession
	err := s.db.QueryRowContext(ctx,
		`SELECT id, token_hash, created_at, last_seen_at, expires_at FROM auth_sessions WHERE token_hash = ?`,
		tokenHash).Scan(&sess.ID, &sess.TokenHash, &sess.CreatedAt, &sess.LastSeenAt, &sess.ExpiresAt)
	if errors.Is(err, sql.ErrNoRows) {
		return AuthSession{}, ErrNotFound
	}
	if err != nil {
		return AuthSession{}, fmt.Errorf("store: get auth session: %w", err)
	}
	return sess, nil
}

// TouchAuthSession updates last_seen_at and optionally expires_at (when
// expiresAt > 0).
func (s *Store) TouchAuthSession(ctx context.Context, id, lastSeen, expiresAt int64) error {
	var err error
	if expiresAt > 0 {
		_, err = s.db.ExecContext(ctx,
			`UPDATE auth_sessions SET last_seen_at = ?, expires_at = ? WHERE id = ?`, lastSeen, expiresAt, id)
	} else {
		_, err = s.db.ExecContext(ctx,
			`UPDATE auth_sessions SET last_seen_at = ? WHERE id = ?`, lastSeen, id)
	}
	if err != nil {
		return fmt.Errorf("store: touch auth session: %w", err)
	}
	return nil
}

// DeleteAuthSession removes a session by id (no error when already gone).
func (s *Store) DeleteAuthSession(ctx context.Context, id int64) error {
	if _, err := s.db.ExecContext(ctx, `DELETE FROM auth_sessions WHERE id = ?`, id); err != nil {
		return fmt.Errorf("store: delete auth session: %w", err)
	}
	return nil
}

// DeleteAuthSessionByHash removes a session by token hash.
func (s *Store) DeleteAuthSessionByHash(ctx context.Context, tokenHash string) error {
	if _, err := s.db.ExecContext(ctx, `DELETE FROM auth_sessions WHERE token_hash = ?`, tokenHash); err != nil {
		return fmt.Errorf("store: delete auth session: %w", err)
	}
	return nil
}

// DeleteOtherAuthSessions removes every session except keepID.
func (s *Store) DeleteOtherAuthSessions(ctx context.Context, keepID int64) error {
	if _, err := s.db.ExecContext(ctx, `DELETE FROM auth_sessions WHERE id <> ?`, keepID); err != nil {
		return fmt.Errorf("store: delete other auth sessions: %w", err)
	}
	return nil
}

// DeleteExpiredAuthSessions removes sessions whose expires_at <= now.
func (s *Store) DeleteExpiredAuthSessions(ctx context.Context, now int64) error {
	if _, err := s.db.ExecContext(ctx, `DELETE FROM auth_sessions WHERE expires_at <= ?`, now); err != nil {
		return fmt.Errorf("store: delete expired auth sessions: %w", err)
	}
	return nil
}

// ResetAuth clears the admin account and all sessions, and wipes every saved
// SSH credential (connections themselves are kept; secrets must be re-entered).
// It is used by LANTERN_AUTH_RESET=1 at startup. Returns the number of
// connections whose secret was cleared.
func (s *Store) ResetAuth(ctx context.Context) (int64, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, fmt.Errorf("store: reset auth: begin: %w", err)
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `DELETE FROM auth_sessions`); err != nil {
		return 0, fmt.Errorf("store: reset auth: sessions: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM auth_users`); err != nil {
		return 0, fmt.Errorf("store: reset auth: users: %w", err)
	}
	res, err := tx.ExecContext(ctx,
		`UPDATE ssh_connections SET secret = NULL, secret_hint = '', updated_at = ? WHERE secret IS NOT NULL OR secret_hint <> ''`,
		time.Now().Unix())
	if err != nil {
		return 0, fmt.Errorf("store: reset auth: connections: %w", err)
	}
	n, _ := res.RowsAffected()
	if err := tx.Commit(); err != nil {
		return 0, fmt.Errorf("store: reset auth: commit: %w", err)
	}
	return n, nil
}

// CountAuthSessions returns the number of stored sessions.
func (s *Store) CountAuthSessions(ctx context.Context) (int, error) {
	var n int
	if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM auth_sessions`).Scan(&n); err != nil {
		return 0, fmt.Errorf("store: count auth sessions: %w", err)
	}
	return n, nil
}

// ChangeAuthPassword atomically updates the admin password hash + KDF salt and
// re-encrypted connection secrets (id -> new ciphertext).
func (s *Store) ChangeAuthPassword(ctx context.Context, passwordHash string, kdfSalt []byte, secrets map[int64][]byte) error {
	if passwordHash == "" || len(kdfSalt) == 0 {
		return errors.New("store: change auth password: hash and salt are required")
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("store: change auth password: begin: %w", err)
	}
	defer tx.Rollback()
	now := time.Now().Unix()
	res, err := tx.ExecContext(ctx,
		`UPDATE auth_users SET password_hash = ?, kdf_salt = ?, updated_at = ? WHERE id = 1`,
		passwordHash, kdfSalt, now)
	if err != nil {
		return fmt.Errorf("store: change auth password: user: %w", err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	for id, secret := range secrets {
		if _, err := tx.ExecContext(ctx,
			`UPDATE ssh_connections SET secret = ?, updated_at = ? WHERE id = ?`, secret, now, id); err != nil {
			return fmt.Errorf("store: change auth password: connection %d: %w", id, err)
		}
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("store: change auth password: commit: %w", err)
	}
	return nil
}
