package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"
)

// ErrSSHConnLimit is not used for now; connections are unbounded.

// SSHConnection is a saved SSH connection configuration. Host may be empty
// when DeviceID is set, meaning "follow the associated device's current
// address". Secret holds the AES-256-GCM ciphertext (nil when no credential
// is saved) and is never serialized to JSON.
type SSHConnection struct {
	ID                 int64  `json:"id"`
	DeviceID           *int64 `json:"device_id"`
	Name               string `json:"name"`
	Host               string `json:"host"`
	Port               int    `json:"port"`
	Username           string `json:"username"`
	AuthType           string `json:"auth_type"`
	Secret             []byte `json:"-"`
	SecretHint         string `json:"secret_hint"`
	HostKeyFingerprint string `json:"host_key_fingerprint"`
	HostKeyAlgo        string `json:"host_key_algo"`
	TerminalType       string `json:"terminal_type"`
	DefaultDir         string `json:"default_dir"`
	Note               string `json:"note"`
	CreatedAt          int64  `json:"created_at"`
	UpdatedAt          int64  `json:"updated_at"`
}

// SSHConnectionPatch is a partial update. Nil pointers leave fields unchanged.
// ClearSecret wipes the saved credential (secret + hint); Secret/Hint set it
// when Secret is non-nil.
type SSHConnectionPatch struct {
	DeviceID           **int64
	Name               *string
	Host               *string
	Port               *int
	Username           *string
	AuthType           *string
	Secret             []byte
	ClearSecret        bool
	SecretHint         *string
	HostKeyFingerprint *string
	HostKeyAlgo        *string
	TerminalType       *string
	DefaultDir         *string
	Note               *string
}

const sshConnectionColumns = `id, device_id, name, host, port, username, auth_type, secret, secret_hint,
	host_key_fingerprint, host_key_algo, terminal_type, default_dir, note, created_at, updated_at`

func scanSSHConnection(r rowScanner) (SSHConnection, error) {
	var (
		c        SSHConnection
		deviceID sql.NullInt64
		secret   []byte
	)
	if err := r.Scan(&c.ID, &deviceID, &c.Name, &c.Host, &c.Port, &c.Username, &c.AuthType, &secret,
		&c.SecretHint, &c.HostKeyFingerprint, &c.HostKeyAlgo, &c.TerminalType, &c.DefaultDir, &c.Note,
		&c.CreatedAt, &c.UpdatedAt); err != nil {
		return SSHConnection{}, err
	}
	if deviceID.Valid {
		v := deviceID.Int64
		c.DeviceID = &v
	}
	if len(secret) > 0 {
		c.Secret = secret
	}
	return c, nil
}

// ListSSHConnections returns every connection ordered by id.
func (s *Store) ListSSHConnections(ctx context.Context) ([]SSHConnection, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT `+sshConnectionColumns+` FROM ssh_connections ORDER BY id ASC`)
	if err != nil {
		return nil, fmt.Errorf("store: list ssh connections: %w", err)
	}
	defer rows.Close()
	out := []SSHConnection{}
	for rows.Next() {
		c, err := scanSSHConnection(rows)
		if err != nil {
			return nil, fmt.Errorf("store: scan ssh connection: %w", err)
		}
		out = append(out, c)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store: iterate ssh connections: %w", err)
	}
	return out, nil
}

// GetSSHConnection loads one connection by id.
func (s *Store) GetSSHConnection(ctx context.Context, id int64) (SSHConnection, error) {
	row := s.db.QueryRowContext(ctx,
		`SELECT `+sshConnectionColumns+` FROM ssh_connections WHERE id = ?`, id)
	c, err := scanSSHConnection(row)
	if errors.Is(err, sql.ErrNoRows) {
		return SSHConnection{}, ErrNotFound
	}
	if err != nil {
		return SSHConnection{}, fmt.Errorf("store: get ssh connection: %w", err)
	}
	return c, nil
}

// CreateSSHConnection inserts a connection and returns it with its id.
func (s *Store) CreateSSHConnection(ctx context.Context, c SSHConnection) (SSHConnection, error) {
	now := time.Now().Unix()
	if c.CreatedAt == 0 {
		c.CreatedAt = now
	}
	c.UpdatedAt = c.CreatedAt
	if c.Port == 0 {
		c.Port = 22
	}
	if c.AuthType == "" {
		c.AuthType = "password"
	}
	if c.TerminalType == "" {
		c.TerminalType = "xterm-256color"
	}
	res, err := s.db.ExecContext(ctx, `
		INSERT INTO ssh_connections (device_id, name, host, port, username, auth_type, secret, secret_hint,
			host_key_fingerprint, host_key_algo, terminal_type, default_dir, note, created_at, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		nullableInt64(c.DeviceID), c.Name, c.Host, c.Port, c.Username, c.AuthType, nullableBytes(c.Secret), c.SecretHint,
		c.HostKeyFingerprint, c.HostKeyAlgo, c.TerminalType, c.DefaultDir, c.Note, c.CreatedAt, c.UpdatedAt)
	if err != nil {
		return SSHConnection{}, fmt.Errorf("store: create ssh connection: %w", err)
	}
	id, err := res.LastInsertId()
	if err != nil {
		return SSHConnection{}, fmt.Errorf("store: create ssh connection: %w", err)
	}
	c.ID = id
	return c, nil
}

// UpdateSSHConnection applies a partial update and returns the fresh row.
func (s *Store) UpdateSSHConnection(ctx context.Context, id int64, p SSHConnectionPatch) (SSHConnection, error) {
	c, err := s.GetSSHConnection(ctx, id)
	if err != nil {
		return SSHConnection{}, err
	}
	if p.DeviceID != nil {
		c.DeviceID = *p.DeviceID
	}
	if p.Name != nil {
		c.Name = *p.Name
	}
	if p.Host != nil {
		c.Host = *p.Host
	}
	if p.Port != nil {
		c.Port = *p.Port
	}
	if p.Username != nil {
		c.Username = *p.Username
	}
	if p.AuthType != nil {
		c.AuthType = *p.AuthType
	}
	if p.ClearSecret {
		c.Secret = nil
		c.SecretHint = ""
	}
	if p.Secret != nil {
		c.Secret = p.Secret
		if p.SecretHint != nil {
			c.SecretHint = *p.SecretHint
		} else {
			c.SecretHint = ""
		}
	} else if p.SecretHint != nil {
		c.SecretHint = *p.SecretHint
	}
	if p.HostKeyFingerprint != nil {
		c.HostKeyFingerprint = *p.HostKeyFingerprint
	}
	if p.HostKeyAlgo != nil {
		c.HostKeyAlgo = *p.HostKeyAlgo
	}
	if p.TerminalType != nil {
		c.TerminalType = *p.TerminalType
	}
	if p.DefaultDir != nil {
		c.DefaultDir = *p.DefaultDir
	}
	if p.Note != nil {
		c.Note = *p.Note
	}
	now := max(time.Now().Unix(), c.UpdatedAt)
	if _, err := s.db.ExecContext(ctx, `
		UPDATE ssh_connections SET device_id = ?, name = ?, host = ?, port = ?, username = ?, auth_type = ?,
			secret = ?, secret_hint = ?, host_key_fingerprint = ?, host_key_algo = ?, terminal_type = ?,
			default_dir = ?, note = ?, updated_at = ?
		WHERE id = ?`,
		nullableInt64(c.DeviceID), c.Name, c.Host, c.Port, c.Username, c.AuthType, nullableBytes(c.Secret), c.SecretHint,
		c.HostKeyFingerprint, c.HostKeyAlgo, c.TerminalType, c.DefaultDir, c.Note, now, id); err != nil {
		return SSHConnection{}, fmt.Errorf("store: update ssh connection: %w", err)
	}
	c.UpdatedAt = now
	return c, nil
}

// UpdateSSHConnectionHostKey records a trusted host key fingerprint.
func (s *Store) UpdateSSHConnectionHostKey(ctx context.Context, id int64, fingerprint, algo string) error {
	res, err := s.db.ExecContext(ctx,
		`UPDATE ssh_connections SET host_key_fingerprint = ?, host_key_algo = ?, updated_at = ? WHERE id = ?`,
		fingerprint, algo, time.Now().Unix(), id)
	if err != nil {
		return fmt.Errorf("store: update ssh host key: %w", err)
	}
	return requireAffected(res, "ssh connection")
}

// DeleteSSHConnection removes a connection.
func (s *Store) DeleteSSHConnection(ctx context.Context, id int64) error {
	res, err := s.db.ExecContext(ctx, `DELETE FROM ssh_connections WHERE id = ?`, id)
	if err != nil {
		return fmt.Errorf("store: delete ssh connection: %w", err)
	}
	return requireAffected(res, "ssh connection")
}

func nullableInt64(v *int64) any {
	if v == nil {
		return nil
	}
	return *v
}

func nullableBytes(b []byte) any {
	if len(b) == 0 {
		return nil
	}
	return b
}

// --- Device-to-device transfer records ---

// SSHTransfer is one device-to-device transfer row (ssh_transfers).
type SSHTransfer struct {
	ID               int64  `json:"id"`
	ConnectionID     *int64 `json:"connection_id"`
	Direction        string `json:"direction"`
	SrcKind          string `json:"src_kind"`
	SrcConnectionID  *int64 `json:"src_connection_id"`
	SrcPath          string `json:"src_path"`
	DstKind          string `json:"dst_kind"`
	DstConnectionID  *int64 `json:"dst_connection_id"`
	DstPath          string `json:"dst_path"`
	Kind             string `json:"kind"`
	TotalBytes       int64  `json:"total_bytes"`
	TransferredBytes int64  `json:"transferred_bytes"`
	Status           string `json:"status"`
	Error            string `json:"error"`
	CreatedAt        int64  `json:"created_at"`
	FinishedAt       int64  `json:"finished_at"`
}

const sshTransferColumns = `id, connection_id, direction, src_kind, src_connection_id, src_path,
	dst_kind, dst_connection_id, dst_path, kind, total_bytes, transferred_bytes, status, error,
	created_at, finished_at`

func scanSSHTransfer(r rowScanner) (SSHTransfer, error) {
	var (
		t                        SSHTransfer
		connID, srcID, dstID     sql.NullInt64
	)
	if err := r.Scan(&t.ID, &connID, &t.Direction, &t.SrcKind, &srcID, &t.SrcPath,
		&t.DstKind, &dstID, &t.DstPath, &t.Kind, &t.TotalBytes, &t.TransferredBytes,
		&t.Status, &t.Error, &t.CreatedAt, &t.FinishedAt); err != nil {
		return SSHTransfer{}, err
	}
	if connID.Valid {
		v := connID.Int64
		t.ConnectionID = &v
	}
	if srcID.Valid {
		v := srcID.Int64
		t.SrcConnectionID = &v
	}
	if dstID.Valid {
		v := dstID.Int64
		t.DstConnectionID = &v
	}
	return t, nil
}

// CreateSSHTransfer inserts a transfer record and returns it with its id.
func (s *Store) CreateSSHTransfer(ctx context.Context, t SSHTransfer) (SSHTransfer, error) {
	if t.CreatedAt == 0 {
		t.CreatedAt = time.Now().Unix()
	}
	if t.Status == "" {
		t.Status = "running"
	}
	if t.Kind == "" {
		t.Kind = "file"
	}
	res, err := s.db.ExecContext(ctx, `
		INSERT INTO ssh_transfers (connection_id, direction, src_kind, src_connection_id, src_path,
			dst_kind, dst_connection_id, dst_path, kind, total_bytes, transferred_bytes, status, error,
			created_at, finished_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		nullableInt64(t.ConnectionID), t.Direction, t.SrcKind, nullableInt64(t.SrcConnectionID), t.SrcPath,
		t.DstKind, nullableInt64(t.DstConnectionID), t.DstPath, t.Kind, t.TotalBytes, t.TransferredBytes,
		t.Status, t.Error, t.CreatedAt, t.FinishedAt)
	if err != nil {
		return SSHTransfer{}, fmt.Errorf("store: create ssh transfer: %w", err)
	}
	id, err := res.LastInsertId()
	if err != nil {
		return SSHTransfer{}, fmt.Errorf("store: create ssh transfer: %w", err)
	}
	t.ID = id
	return t, nil
}

// GetSSHTransfer loads one transfer by id.
func (s *Store) GetSSHTransfer(ctx context.Context, id int64) (SSHTransfer, error) {
	row := s.db.QueryRowContext(ctx,
		`SELECT `+sshTransferColumns+` FROM ssh_transfers WHERE id = ?`, id)
	t, err := scanSSHTransfer(row)
	if errors.Is(err, sql.ErrNoRows) {
		return SSHTransfer{}, ErrNotFound
	}
	if err != nil {
		return SSHTransfer{}, fmt.Errorf("store: get ssh transfer: %w", err)
	}
	return t, nil
}

// UpdateSSHTransfer persists progress and/or terminal state.
func (s *Store) UpdateSSHTransfer(ctx context.Context, t SSHTransfer) error {
	_, err := s.db.ExecContext(ctx, `
		UPDATE ssh_transfers SET total_bytes = ?, transferred_bytes = ?, status = ?, error = ?,
			finished_at = ?, kind = ? WHERE id = ?`,
		t.TotalBytes, t.TransferredBytes, t.Status, t.Error, t.FinishedAt, t.Kind, t.ID)
	if err != nil {
		return fmt.Errorf("store: update ssh transfer: %w", err)
	}
	return nil
}

// ListSSHTransfers returns the most recent transfers (id descending).
func (s *Store) ListSSHTransfers(ctx context.Context, limit int) ([]SSHTransfer, error) {
	if limit <= 0 {
		limit = 20
	}
	if limit > 200 {
		limit = 200
	}
	rows, err := s.db.QueryContext(ctx,
		`SELECT `+sshTransferColumns+` FROM ssh_transfers ORDER BY id DESC LIMIT ?`, limit)
	if err != nil {
		return nil, fmt.Errorf("store: list ssh transfers: %w", err)
	}
	defer rows.Close()
	out := []SSHTransfer{}
	for rows.Next() {
		t, err := scanSSHTransfer(rows)
		if err != nil {
			return nil, fmt.Errorf("store: scan ssh transfer: %w", err)
		}
		out = append(out, t)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store: iterate ssh transfers: %w", err)
	}
	return out, nil
}

// HasRunningSSHTransfer reports whether an identical running transfer exists
// (same source connection/path and destination connection/path).
func (s *Store) HasRunningSSHTransfer(ctx context.Context, srcConnID *int64, srcPath string, dstConnID *int64, dstPath string) (bool, error) {
	var n int
	err := s.db.QueryRowContext(ctx, `
		SELECT COUNT(*) FROM ssh_transfers
		WHERE status = 'running'
		  AND COALESCE(src_connection_id, -1) = COALESCE(?, -1) AND src_path = ?
		  AND COALESCE(dst_connection_id, -1) = COALESCE(?, -1) AND dst_path = ?`,
		nullableInt64(srcConnID), srcPath, nullableInt64(dstConnID), dstPath).Scan(&n)
	if err != nil {
		return false, fmt.Errorf("store: has running ssh transfer: %w", err)
	}
	return n > 0, nil
}

// DeleteSSHTransfer removes a finished transfer record.
func (s *Store) DeleteSSHTransfer(ctx context.Context, id int64) error {
	res, err := s.db.ExecContext(ctx, `DELETE FROM ssh_transfers WHERE id = ?`, id)
	if err != nil {
		return fmt.Errorf("store: delete ssh transfer: %w", err)
	}
	return requireAffected(res, "ssh transfer")
}

// FailRunningTransfers marks every still-running transfer as failed after a
// service restart. It returns the number of rows updated.
func (s *Store) FailRunningTransfers(ctx context.Context) (int64, error) {
	now := time.Now().Unix()
	res, err := s.db.ExecContext(ctx, `
		UPDATE ssh_transfers SET status = 'failed', error = '服务重启，传输中断', finished_at = ?
		WHERE status = 'running'`, now)
	if err != nil {
		return 0, fmt.Errorf("store: fail running transfers: %w", err)
	}
	n, _ := res.RowsAffected()
	return n, nil
}
