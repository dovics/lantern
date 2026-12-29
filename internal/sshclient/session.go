package sshclient

import (
	"context"
	"fmt"

	"golang.org/x/crypto/ssh"
)

// Session is one SSH connection with an SFTP subsystem attached. Helper for
// HTTP file operations and transfer endpoints. Call Close when done.
type Session struct {
	SSH      *ssh.Client
	SFTP     *SFTP
	Observed HostKeyObserved
}

// OpenSession dials SSH (with TOFU host key checks) and starts an SFTP
// subsystem. On any error nothing is left open.
func OpenSession(ctx context.Context, opts DialOptions) (*Session, error) {
	dialed, err := Dial(ctx, opts)
	if err != nil {
		return nil, err
	}
	sc, err := NewSFTP(dialed.Client)
	if err != nil {
		_ = dialed.Client.Close()
		return nil, fmt.Errorf("启动 SFTP 会话失败: %w", err)
	}
	return &Session{SSH: dialed.Client, SFTP: sc, Observed: dialed.Observed}, nil
}

// Close closes the SFTP subsystem and the SSH connection.
func (s *Session) Close() {
	if s == nil {
		return
	}
	if s.SFTP != nil {
		_ = s.SFTP.Close()
	}
	if s.SSH != nil {
		_ = s.SSH.Close()
	}
}
