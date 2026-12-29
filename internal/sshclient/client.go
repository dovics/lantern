package sshclient

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"strconv"
	"time"

	"golang.org/x/crypto/ssh"
)

// DialTimeout is the SSH connect timeout (spec §4).
const DialTimeout = 10 * time.Second

// Host key verification errors carrying the observed fingerprint.
var (
	// ErrHostKeyUntrusted is returned when the host has no trusted fingerprint
	// and the caller did not pass trust=true.
	ErrHostKeyUntrusted = errors.New("主机指纹未信任")
	// ErrHostKeyMismatch is returned when the host presents a different key
	// than the trusted fingerprint. It is never bypassable by a request flag.
	ErrHostKeyMismatch = errors.New("主机指纹已变化")
)

// HostKeyError carries the fingerprint seen on the wire.
type HostKeyError struct {
	Err         error
	Fingerprint string
	Algo        string
}

func (e *HostKeyError) Error() string { return e.Err.Error() }
func (e *HostKeyError) Unwrap() error { return e.Err }

// HostKeyCallback implements TOFU host key verification:
//   - trusted == "" && !trust: reject with ErrHostKeyUntrusted (no credentials sent)
//   - trusted == "" && trust: accept and report the fingerprint via onAccept
//   - trusted == fp: accept
//   - trusted != fp: reject with ErrHostKeyMismatch (never bypassable)
//
// The callback records the observed fingerprint/algo through the returned
// closure values assigned by Dial.
func hostKeyCallback(trusted string, trust bool, observed *HostKeyObserved) ssh.HostKeyCallback {
	return func(hostname string, remote net.Addr, key ssh.PublicKey) error {
		fp := ssh.FingerprintSHA256(key)
		observed.Fingerprint = fp
		observed.Algo = key.Type()
		observed.Host = hostname
		if trusted != "" {
			if trusted == fp {
				return nil
			}
			return &HostKeyError{Err: ErrHostKeyMismatch, Fingerprint: fp, Algo: key.Type()}
		}
		if trust {
			return nil
		}
		return &HostKeyError{Err: ErrHostKeyUntrusted, Fingerprint: fp, Algo: key.Type()}
	}
}

// HostKeyObserved is filled by the host key callback during a handshake.
type HostKeyObserved struct {
	Fingerprint string
	Algo        string
	Host        string
}

// DialOptions configures Dial.
type DialOptions struct {
	Host     string
	Port     int
	Username string
	Creds    Credentials
	// TrustedFingerprint is the connection's stored fingerprint ("" = none yet).
	TrustedFingerprint string
	// TrustHostKey accepts an unknown fingerprint on first use. A mismatch
	// against a stored fingerprint is always rejected.
	TrustHostKey bool
	// Timeout overrides DialTimeout when > 0.
	Timeout time.Duration
	// ClientVersion / HostKey are test hooks (optional).
	ClientVersion string
}

// Dialed is a live SSH connection plus what was observed during the handshake.
type Dialed struct {
	Client   *ssh.Client
	Observed HostKeyObserved
	// TrustedNow is true when the connection was accepted under a stored or
	// first-use trust decision (i.e. TrustHostKey was used for an unknown key
	// or the fingerprint matched).
	TrustedNow bool
}

// authMethods builds the ssh.AuthMethod list from Credentials. An empty
// credential set yields no methods (the server rejects the handshake).
func authMethods(c Credentials) ([]ssh.AuthMethod, error) {
	switch c.AuthType {
	case "", "password":
		if c.Password == "" {
			return nil, nil
		}
		return []ssh.AuthMethod{ssh.Password(c.Password)}, nil
	case "key":
		signer, _, err := ParsePrivateKey(c.PrivateKeyPEM, c.Passphrase)
		if err != nil {
			return nil, err
		}
		return []ssh.AuthMethod{ssh.PublicKeys(signer)}, nil
	default:
		return nil, fmt.Errorf("invalid auth_type %q", c.AuthType)
	}
}

// Dial connects to the SSH server with the given credentials, enforcing host
// key verification before any credential is sent (the host key exchange
// happens before userauth in the SSH protocol). Dial must be called with the
// caller's context; cancellation closes the connection.
func Dial(ctx context.Context, opts DialOptions) (*Dialed, error) {
	host := opts.Host
	if host == "" {
		return nil, errors.New("主机地址为空")
	}
	port := opts.Port
	if port <= 0 {
		port = 22
	}
	methods, err := authMethods(opts.Creds)
	if err != nil {
		return nil, err
	}
	var observed HostKeyObserved
	cfg := &ssh.ClientConfig{
		User:            opts.Username,
		Auth:            methods,
		HostKeyCallback: hostKeyCallback(opts.TrustedFingerprint, opts.TrustHostKey, &observed),
		Timeout:         DialTimeout,
	}
	if opts.ClientVersion != "" {
		cfg.ClientVersion = opts.ClientVersion
	}
	if opts.Timeout > 0 {
		cfg.Timeout = opts.Timeout
	}
	addr := net.JoinHostPort(host, fmt.Sprintf("%d", port))
	d := net.Dialer{Timeout: cfg.Timeout}
	// Context-aware connect that also tolerates older Go versions.
	rawConn, err := d.DialContext(ctx, "tcp", addr)
	if err != nil {
		return nil, fmt.Errorf("连接 %s 失败: %w", addr, err)
	}
	// Bound the handshake by the context and the dial timeout.
	deadline := time.Now().Add(cfg.Timeout)
	if dl, ok := ctx.Deadline(); ok && dl.Before(deadline) {
		deadline = dl
	}
	_ = rawConn.SetDeadline(deadline)
	conn, chans, reqs, err := ssh.NewClientConn(rawConn, addr, cfg)
	if err != nil {
		_ = rawConn.Close()
		// Preserve host key errors with the observed fingerprint.
		var hk *HostKeyError
		if errors.As(err, &hk) {
			if hk.Fingerprint == "" {
				hk.Fingerprint = observed.Fingerprint
				hk.Algo = observed.Algo
			}
			return nil, hk
		}
		return nil, err
	}
	_ = rawConn.SetDeadline(time.Time{})
	client := ssh.NewClient(conn, chans, reqs)
	return &Dialed{
		Client:     client,
		Observed:   observed,
		TrustedNow: opts.TrustedFingerprint == observed.Fingerprint || opts.TrustHostKey,
	}, nil
}

// ShellOptions configures a PTY shell session.
type ShellOptions struct {
	Term string
	Cols int
	Rows int
	// Env holds optional environment variables (LANG etc).
	Env []string
}

// Shell is an interactive PTY shell bound to pipes.
type Shell struct {
	session *ssh.Session
	stdin   io.WriteCloser
	stdout  io.Reader
}

// StartShell opens a session, requests a PTY and starts an interactive shell.
// The remote PTY merges stdout and stderr into a single stream: read it via
// Read and write input via Write.
func StartShell(client *ssh.Client, opts ShellOptions) (*Shell, error) {
	if client == nil {
		return nil, errors.New("ssh client is nil")
	}
	term := opts.Term
	if term == "" {
		term = "xterm-256color"
	}
	cols, rows := opts.Cols, opts.Rows
	if cols <= 0 {
		cols = 80
	}
	if rows <= 0 {
		rows = 24
	}
	sess, err := client.NewSession()
	if err != nil {
		return nil, fmt.Errorf("new session: %w", err)
	}
	if err := sess.RequestPty(term, rows, cols, ssh.TerminalModes{
		ssh.ECHO:          1,
		ssh.TTY_OP_ISPEED: 14400,
		ssh.TTY_OP_OSPEED: 14400,
	}); err != nil {
		_ = sess.Close()
		return nil, fmt.Errorf("request pty: %w", err)
	}
	for _, kv := range opts.Env {
		if k, v, ok := splitEnv(kv); ok {
			_ = sess.Setenv(k, v)
		}
	}
	stdin, err := sess.StdinPipe()
	if err != nil {
		_ = sess.Close()
		return nil, fmt.Errorf("stdin pipe: %w", err)
	}
	stdout, err := sess.StdoutPipe()
	if err != nil {
		_ = sess.Close()
		return nil, fmt.Errorf("stdout pipe: %w", err)
	}
	// Merge any stderr (PTY normally sends it on stdout already).
	sess.Stderr = sess.Stdout
	if err := sess.Shell(); err != nil {
		_ = sess.Close()
		return nil, fmt.Errorf("start shell: %w", err)
	}
	return &Shell{session: sess, stdin: stdin, stdout: stdout}, nil
}

// Read reads shell output bytes.
func (s *Shell) Read(p []byte) (int, error) { return s.stdout.Read(p) }

// Write sends input bytes to the remote shell.
func (s *Shell) Write(p []byte) (int, error) { return s.stdin.Write(p) }

// Resize sends a window-change to the remote PTY.
func (s *Shell) Resize(cols, rows int) error {
	if cols <= 0 || rows <= 0 {
		return nil
	}
	return s.session.WindowChange(rows, cols)
}

// Wait blocks until the remote shell exits and returns its exit status.
func (s *Shell) Wait() error { return s.session.Wait() }

// Close closes the underlying SSH session.
func (s *Shell) Close() error {
	_ = s.stdin.Close()
	return s.session.Close()
}

func splitEnv(kv string) (string, string, bool) {
	for i := 0; i < len(kv); i++ {
		if kv[i] == '=' {
			return kv[:i], kv[i+1:], true
		}
	}
	return "", "", false
}

// ProbeHostKey connects and completes the SSH key exchange only (no
// credentials are sent) to observe the server's host key. It is used to fetch
// the actual fingerprint for the host-key accept endpoint.
func ProbeHostKey(ctx context.Context, host string, port int, timeout time.Duration) (HostKeyObserved, error) {
	if host == "" {
		return HostKeyObserved{}, errors.New("host is empty")
	}
	if port <= 0 {
		port = 22
	}
	if timeout <= 0 {
		timeout = DialTimeout
	}
	var observed HostKeyObserved
	cfg := &ssh.ClientConfig{
		User:    "lantern-probe",
		Timeout: timeout,
		HostKeyCallback: func(hostname string, remote net.Addr, key ssh.PublicKey) error {
			observed.Fingerprint = ssh.FingerprintSHA256(key)
			observed.Algo = key.Type()
			observed.Host = hostname
			return nil
		},
	}
	addr := net.JoinHostPort(host, strconv.Itoa(port))
	d := net.Dialer{Timeout: timeout}
	rawConn, err := d.DialContext(ctx, "tcp", addr)
	if err != nil {
		return HostKeyObserved{}, fmt.Errorf("连接 %s 失败: %w", addr, err)
	}
	deadline := time.Now().Add(timeout)
	if dl, ok := ctx.Deadline(); ok && dl.Before(deadline) {
		deadline = dl
	}
	_ = rawConn.SetDeadline(deadline)
	conn, chans, reqs, err := ssh.NewClientConn(rawConn, addr, cfg)
	if err != nil {
		_ = rawConn.Close()
		if observed.Fingerprint != "" {
			// Key exchange completed; auth failed as expected without creds.
			return observed, nil
		}
		return HostKeyObserved{}, err
	}
	_ = rawConn.SetDeadline(time.Time{})
	ssh.NewClient(conn, chans, reqs).Close()
	return observed, nil
}
