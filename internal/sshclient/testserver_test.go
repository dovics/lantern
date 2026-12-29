package sshclient

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/binary"
	"errors"
	"io"
	"net"
	"os"
	"path"
	"sync"
	"testing"

	"github.com/pkg/sftp"
	"golang.org/x/crypto/ssh"
)

// testSSHServer is an in-process SSH server for tests: password/key auth,
// exec/shell echo sessions and an SFTP subsystem serving files under Root.
type testSSHServer struct {
	t          *testing.T
	Root       string
	Password   string
	Authorized ssh.PublicKey

	mu       sync.Mutex
	signers  []ssh.Signer
	config   *ssh.ServerConfig
	listener net.Listener
	conns    []net.Conn

	// ExecHook, when set, handles "exec" requests (used for the sftp subsystem
	// dispatch); nil means: "sftp" starts the SFTP server, others echo.
	execCount int
	shellHook func(channel ssh.Channel)
}

// newTestSSHServer starts a server. Password is "pw"; Authorized is the client
// key allowed for public-key auth (optional). Root is a temp dir.
func newTestSSHServer(t *testing.T, password string) *testSSHServer {
	t.Helper()
	root := t.TempDir()
	// Resolve symlinks: sftp.NewServer uses the OS path for realpath.
	if r, err := os.Open(root); err == nil {
		_ = r.Close()
	}
	s := &testSSHServer{t: t, Root: root, Password: password}
	_, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	signer, err := ssh.NewSignerFromKey(priv)
	if err != nil {
		t.Fatal(err)
	}
	s.signers = append(s.signers, signer)
	cfg := &ssh.ServerConfig{
		PasswordCallback: func(c ssh.ConnMetadata, pw []byte) (*ssh.Permissions, error) {
			if s.Password != "" && string(pw) == s.Password {
				return &ssh.Permissions{}, nil
			}
			return nil, errors.New("auth failed")
		},
		PublicKeyCallback: func(c ssh.ConnMetadata, key ssh.PublicKey) (*ssh.Permissions, error) {
			if s.Authorized != nil && string(key.Marshal()) == string(s.Authorized.Marshal()) {
				return &ssh.Permissions{}, nil
			}
			return nil, errors.New("auth failed")
		},
	}
	cfg.AddHostKey(signer)
	s.config = cfg
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	s.listener = ln
	go s.serve()
	t.Cleanup(func() { s.Close() })
	return s
}

// Addr returns host:port.
func (s *testSSHServer) Addr() (string, int) {
	host, port := splitHostPort(s.t, s.listener.Addr().String())
	return host, port
}

func splitHostPort(t *testing.T, addr string) (string, int) {
	t.Helper()
	host, p, err := net.SplitHostPort(addr)
	if err != nil {
		t.Fatal(err)
	}
	var port int
	for i := 0; i < len(p); i++ {
		port = port*10 + int(p[i]-'0')
	}
	return host, port
}

// HostKey returns the server's public host key.
func (s *testSSHServer) HostKey() ssh.PublicKey { return s.signers[0].PublicKey() }

// Fingerprint returns the SHA256 fingerprint of the server host key.
func (s *testSSHServer) Fingerprint() string {
	return ssh.FingerprintSHA256(s.signers[0].PublicKey())
}

// ReplaceHostKey rotates the server host key (for mismatch tests).
func (s *testSSHServer) ReplaceHostKey() {
	_, priv, _ := ed25519.GenerateKey(rand.Reader)
	signer, _ := ssh.NewSignerFromKey(priv)
	s.mu.Lock()
	s.signers = []ssh.Signer{signer}
	// ServerConfig picks the first host key.
	s.config.AddHostKey(signer)
	s.mu.Unlock()
}

func (s *testSSHServer) Close() {
	_ = s.listener.Close()
	s.mu.Lock()
	for _, c := range s.conns {
		_ = c.Close()
	}
	s.mu.Unlock()
}

func (s *testSSHServer) serve() {
	for {
		conn, err := s.listener.Accept()
		if err != nil {
			return
		}
		s.mu.Lock()
		s.conns = append(s.conns, conn)
		s.mu.Unlock()
		go s.handleConn(conn)
	}
}

func (s *testSSHServer) handleConn(conn net.Conn) {
	sconn, chans, reqs, err := ssh.NewServerConn(conn, s.config)
	if err != nil {
		_ = conn.Close()
		return
	}
	go ssh.DiscardRequests(reqs)
	for newChan := range chans {
		if newChan.ChannelType() != "session" {
			_ = newChan.Reject(ssh.UnknownChannelType, "unknown")
			continue
		}
		ch, requests, err := newChan.Accept()
		if err != nil {
			continue
		}
		go s.handleSession(sconn, ch, requests)
	}
}

func (s *testSSHServer) handleSession(sconn *ssh.ServerConn, ch ssh.Channel, requests <-chan *ssh.Request) {
	defer ch.Close()
	var (
		winMu   sync.Mutex
		winCols int
		winRows int
	)
	_ = winMu
	_ = winCols
	_ = winRows
	for req := range requests {
		switch req.Type {
		case "subsystem":
			name := ""
			if len(req.Payload) >= 4 {
				l := binary.BigEndian.Uint32(req.Payload[:4])
				if int(4+l) <= len(req.Payload) {
					name = string(req.Payload[4 : 4+l])
				}
			}
			if name == "sftp" {
				if req.WantReply {
					_ = req.Reply(true, nil)
				}
				srv, err := sftp.NewServer(ch, sftp.WithServerWorkingDirectory(s.Root))
				if err != nil {
					_, _ = ch.SendRequest("exit-status", false, exitStatusPayload(1))
					return
				}
				_ = srv.Serve()
				_, _ = ch.SendRequest("exit-status", false, exitStatusPayload(0))
				return
			}
			if req.WantReply {
				_ = req.Reply(false, nil)
			}
		case "pty-req":
			// payload: term string + width(4) height(4)
			if len(req.Payload) > 8 {
				termlen := binary.BigEndian.Uint32(req.Payload[:4])
				off := 4 + int(termlen)
				if off+8 <= len(req.Payload) {
					winWidth := binary.BigEndian.Uint32(req.Payload[off : off+4])
					winHeight := binary.BigEndian.Uint32(req.Payload[off+4 : off+8])
					winMu.Lock()
					winCols, winRows = int(winWidth), int(winHeight)
					winMu.Unlock()
				}
			}
			if req.WantReply {
				_ = req.Reply(true, nil)
			}
		case "window-change":
			if len(req.Payload) >= 8 {
				winMu.Lock()
				winCols = int(binary.BigEndian.Uint32(req.Payload[0:4]))
				winRows = int(binary.BigEndian.Uint32(req.Payload[4:8]))
				winMu.Unlock()
			}
			if req.WantReply {
				_ = req.Reply(true, nil)
			}
		case "shell":
			if req.WantReply {
				_ = req.Reply(true, nil)
			}
			if s.shellHook != nil {
				s.shellHook(ch)
				return
			}
			// Echo shell: send banner, echo input, exit when "exit\n" seen.
			_, _ = io.WriteString(ch, "welcome\r\n")
			go func() {
				buf := make([]byte, 1024)
				for {
					n, err := ch.Read(buf)
					if n > 0 {
						data := string(buf[:n])
						if data == "exit\n" || data == "exit\r" {
							_, _ = ch.SendRequest("exit-status", false, exitStatusPayload(0))
							_ = ch.Close()
							return
						}
						_, _ = ch.Write(buf[:n])
					}
					if err != nil {
						return
					}
				}
			}()
			return
		case "exec":
			cmd := ""
			if len(req.Payload) >= 4 {
				l := binary.BigEndian.Uint32(req.Payload[:4])
				if int(4+l) <= len(req.Payload) {
					cmd = string(req.Payload[4 : 4+l])
				}
			}
			s.mu.Lock()
			s.execCount++
			s.mu.Unlock()
			if cmd == "sftp" || cmd == "/usr/lib/openssh/sftp-server" {
				if req.WantReply {
					_ = req.Reply(true, nil)
				}
				srv, err := sftp.NewServer(ch, sftp.WithServerWorkingDirectory(s.Root))
				if err != nil {
					_, _ = ch.SendRequest("exit-status", false, exitStatusPayload(1))
					return
				}
				_ = srv.Serve()
				_, _ = ch.SendRequest("exit-status", false, exitStatusPayload(0))
				return
			}
			if req.WantReply {
				_ = req.Reply(true, nil)
			}
			_, _ = io.WriteString(ch, "ok")
			_, _ = ch.SendRequest("exit-status", false, exitStatusPayload(0))
			_ = ch.Close()
			return
		case "env":
			if req.WantReply {
				_ = req.Reply(true, nil)
			}
		default:
			if req.WantReply {
				_ = req.Reply(false, nil)
			}
		}
	}
}

func exitStatusPayload(code uint32) []byte {
	b := make([]byte, 4)
	binary.BigEndian.PutUint32(b, code)
	return b
}

// WriteFile writes a file under the server root at relPath.
func (s *testSSHServer) WriteFile(relPath string, data []byte) string {
	s.t.Helper()
	full := path.Join(s.Root, relPath)
	if err := os.MkdirAll(path.Dir(full), 0o755); err != nil {
		s.t.Fatal(err)
	}
	if err := os.WriteFile(full, data, 0o644); err != nil {
		s.t.Fatal(err)
	}
	return full
}

// ReadFile reads a file under the server root.
func (s *testSSHServer) ReadFile(relPath string) []byte {
	s.t.Helper()
	full := path.Join(s.Root, relPath)
	data, err := os.ReadFile(full)
	if err != nil {
		s.t.Fatal(err)
	}
	return data
}

// MkdirAll creates a directory under the server root.
func (s *testSSHServer) MkdirAll(relPath string) string {
	s.t.Helper()
	full := path.Join(s.Root, relPath)
	if err := os.MkdirAll(full, 0o755); err != nil {
		s.t.Fatal(err)
	}
	return full
}

// Symlink creates a symlink under the server root.
func (s *testSSHServer) Symlink(target, linkRel string) {
	s.t.Helper()
	full := path.Join(s.Root, linkRel)
	if err := os.Symlink(target, full); err != nil {
		s.t.Fatal(err)
	}
}
