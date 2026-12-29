package api

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/binary"
	"errors"
	"io"
	"net"
	"os"
	"path"
	"testing"

	"github.com/pkg/sftp"
	"golang.org/x/crypto/ssh"
)

// testSSHServer is an in-process SSH+SFTP server for API tests. Password auth
// is enabled with a fixed password; the shell echoes input, emits a banner on
// start and exits on "exit\n".
type testSSHServer struct {
	t        *testing.T
	Root     string
	Password string
	signer   ssh.Signer
	config   *ssh.ServerConfig
	listener net.Listener
}

func newTestSSHServer(t *testing.T, password string) *testSSHServer {
	t.Helper()
	s := &testSSHServer{t: t, Root: t.TempDir(), Password: password}
	_, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	signer, err := ssh.NewSignerFromKey(priv)
	if err != nil {
		t.Fatal(err)
	}
	s.signer = signer
	cfg := &ssh.ServerConfig{
		PasswordCallback: func(c ssh.ConnMetadata, pw []byte) (*ssh.Permissions, error) {
			if s.Password != "" && string(pw) == s.Password {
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
	t.Cleanup(func() { _ = ln.Close() })
	return s
}

func (s *testSSHServer) Addr() (string, int) {
	host, p, err := net.SplitHostPort(s.listener.Addr().String())
	if err != nil {
		s.t.Fatal(err)
	}
	port := 0
	for i := 0; i < len(p); i++ {
		port = port*10 + int(p[i]-'0')
	}
	return host, port
}

func (s *testSSHServer) Fingerprint() string {
	return ssh.FingerprintSHA256(s.signer.PublicKey())
}

func (s *testSSHServer) RotateHostKey() {
	_, priv, _ := ed25519.GenerateKey(rand.Reader)
	signer, _ := ssh.NewSignerFromKey(priv)
	s.signer = signer
	s.config.AddHostKey(signer)
}

func (s *testSSHServer) serve() {
	for {
		conn, err := s.listener.Accept()
		if err != nil {
			return
		}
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

func (s *testSSHServer) handleSession(_ *ssh.ServerConn, ch ssh.Channel, requests <-chan *ssh.Request) {
	defer ch.Close()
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
					_, _ = ch.SendRequest("exit-status", false, exitStatus(1))
					return
				}
				_ = srv.Serve()
				_, _ = ch.SendRequest("exit-status", false, exitStatus(0))
				return
			}
			if req.WantReply {
				_ = req.Reply(false, nil)
			}
		case "pty-req", "window-change", "env":
			if req.WantReply {
				_ = req.Reply(true, nil)
			}
		case "shell":
			if req.WantReply {
				_ = req.Reply(true, nil)
			}
			_, _ = io.WriteString(ch, "welcome\r\n")
			// Echo loop blocks this handler until the channel closes/exit.
			buf := make([]byte, 1024)
			for {
				n, err := ch.Read(buf)
				if n > 0 {
					data := string(buf[:n])
					if data == "exit\n" || data == "exit\r" {
						_, _ = ch.SendRequest("exit-status", false, exitStatus(0))
						_ = ch.Close()
						return
					}
					_, _ = ch.Write(buf[:n])
				}
				if err != nil {
					return
				}
			}
		default:
			if req.WantReply {
				_ = req.Reply(false, nil)
			}
		}
	}
}

func exitStatus(code uint32) []byte {
	b := make([]byte, 4)
	binary.BigEndian.PutUint32(b, code)
	return b
}

func (s *testSSHServer) writeFile(rel string, data []byte) string {
	s.t.Helper()
	full := path.Join(s.Root, rel)
	if err := os.MkdirAll(path.Dir(full), 0o755); err != nil {
		s.t.Fatal(err)
	}
	if err := os.WriteFile(full, data, 0o644); err != nil {
		s.t.Fatal(err)
	}
	return full
}

func (s *testSSHServer) readFile(rel string) []byte {
	s.t.Helper()
	data, err := os.ReadFile(path.Join(s.Root, rel))
	if err != nil {
		s.t.Fatal(err)
	}
	return data
}

func (s *testSSHServer) mkdirAll(rel string) string {
	s.t.Helper()
	full := path.Join(s.Root, rel)
	if err := os.MkdirAll(full, 0o755); err != nil {
		s.t.Fatal(err)
	}
	return full
}
