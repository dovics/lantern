package sshclient

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/pem"
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/dovics/lantern/internal/scanner"
	"golang.org/x/crypto/ssh"
)

func TestEffectiveHost(t *testing.T) {
	lan := &scanner.Device{IP: "192.168.1.59", Network: scanner.NetworkLAN}
	cases := []struct {
		name             string
		host             string
		dev              *scanner.Device
		wantRes, wantEff string
	}{
		{"no device", "10.0.0.1", nil, "", "10.0.0.1"},
		{"no device empty host", "", nil, "", ""},
		{"device follow", "", lan, "192.168.1.59", "192.168.1.59"},
		{"device override", "10.0.0.9", lan, "192.168.1.59", "10.0.0.9"},
		{"device without ip", "", &scanner.Device{Network: scanner.NetworkLAN}, "", ""},
		{"tailnet ip", "", &scanner.Device{Network: scanner.NetworkTailnet, IP: "100.64.0.5"}, "100.64.0.5", "100.64.0.5"},
		{"tailnet cur_addr host:port", "", &scanner.Device{Network: scanner.NetworkTailnet, CurAddr: "192.168.1.49:41641"}, "192.168.1.49", "192.168.1.49"},
		{"tailnet dns", "", &scanner.Device{Network: scanner.NetworkTailnet, TailnetDNSName: "dev1.tail.ts.net"}, "dev1.tail.ts.net", "dev1.tail.ts.net"},
		{"tailnet cur_addr ipv6", "", &scanner.Device{Network: scanner.NetworkTailnet, CurAddr: "[fd7a:115c:a1e0::1]:41641"}, "fd7a:115c:a1e0::1", "fd7a:115c:a1e0::1"},
		{"tailnet cur_addr bare", "", &scanner.Device{Network: scanner.NetworkTailnet, CurAddr: "192.168.1.49"}, "192.168.1.49", "192.168.1.49"},
	}
	for _, c := range cases {
		res, eff := EffectiveHost(c.host, c.dev)
		if res != c.wantRes || eff != c.wantEff {
			t.Errorf("%s: EffectiveHost(%q, %+v) = (%q, %q), want (%q, %q)", c.name, c.host, c.dev, res, eff, c.wantRes, c.wantEff)
		}
	}
}

func generateTestKeyPEM(t *testing.T, passphrase string) (string, ssh.PublicKey) {
	t.Helper()
	_, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	var block *pem.Block
	if passphrase == "" {
		block, err = ssh.MarshalPrivateKey(priv, "")
	} else {
		block, err = ssh.MarshalPrivateKeyWithPassphrase(priv, "", []byte(passphrase))
	}
	if err != nil {
		t.Fatal(err)
	}
	signer, err := ssh.NewSignerFromKey(priv)
	if err != nil {
		t.Fatal(err)
	}
	return string(pem.EncodeToMemory(block)), signer.PublicKey()
}

func TestParsePrivateKeyVariants(t *testing.T) {
	pemPlain, pub := generateTestKeyPEM(t, "")
	signer, hint, err := ParsePrivateKey(pemPlain, "")
	if err != nil {
		t.Fatalf("plain key: %v", err)
	}
	if hint != "ed25519" {
		t.Errorf("hint = %q, want ed25519", hint)
	}
	if string(signer.PublicKey().Marshal()) != string(pub.Marshal()) {
		t.Error("parsed key mismatch")
	}
	// Trailing whitespace / CRLF tolerated.
	if _, _, err := ParsePrivateKey(strings.ReplaceAll(pemPlain, "\n", "\r\n")+"\n\n", ""); err != nil {
		t.Errorf("crlf key: %v", err)
	}
	// Encrypted key: fails without passphrase, succeeds with it, fails with wrong.
	pemEnc, _ := generateTestKeyPEM(t, "secret-pass")
	if _, _, err := ParsePrivateKey(pemEnc, ""); !errors.Is(err, ErrInvalidPrivateKey) {
		t.Errorf("encrypted key without passphrase err = %v", err)
	}
	if _, _, err := ParsePrivateKey(pemEnc, "wrong"); !errors.Is(err, ErrInvalidPrivateKey) {
		t.Errorf("encrypted key wrong passphrase err = %v", err)
	}
	if _, hint, err := ParsePrivateKey(pemEnc, "secret-pass"); err != nil || hint != "ed25519" {
		t.Errorf("encrypted key with passphrase = %q err=%v", hint, err)
	}
	// Also accepts a plain key when a passphrase is provided.
	if _, _, err := ParsePrivateKey(pemPlain, "unused"); err != nil {
		t.Errorf("plain key with passphrase: %v", err)
	}
	// Garbage.
	for _, bad := range []string{"", "not a key", "-----BEGIN OPENSSH PRIVATE KEY-----\nabc\n-----END OPENSSH PRIVATE KEY-----"} {
		if _, _, err := ParsePrivateKey(bad, ""); !errors.Is(err, ErrInvalidPrivateKey) {
			t.Errorf("bad key %q err = %v", bad, err)
		}
	}
}

func TestSecretEncodeDecode(t *testing.T) {
	pemPlain, _ := generateTestKeyPEM(t, "")
	blob, hint, err := SecretPlaintext("key", "", pemPlain, "pp")
	if err != nil || hint != "ed25519" {
		t.Fatalf("SecretPlaintext key = %q err=%v", hint, err)
	}
	if !strings.Contains(string(blob), `"pem"`) || !strings.Contains(string(blob), `"passphrase":"pp"`) {
		t.Errorf("key secret JSON = %s", blob)
	}
	creds, err := ParseSecret("key", blob)
	if err != nil || creds.AuthType != "key" || creds.Passphrase != "pp" || !strings.Contains(creds.PrivateKeyPEM, "PRIVATE KEY") {
		t.Errorf("ParseSecret key = %+v err=%v", creds, err)
	}
	pw, hint, err := SecretPlaintext("password", "hunter2", "", "")
	if err != nil || hint != "password" || string(pw) != "hunter2" {
		t.Errorf("password secret = %q %q err=%v", pw, hint, err)
	}
	creds, err = ParseSecret("password", pw)
	if err != nil || creds.Password != "hunter2" {
		t.Errorf("ParseSecret password = %+v err=%v", creds, err)
	}
	if _, _, err := SecretPlaintext("key", "", "garbage", ""); !errors.Is(err, ErrInvalidPrivateKey) {
		t.Errorf("bad key err = %v", err)
	}
}

func TestDialHostKeyTOFU(t *testing.T) {
	srv := newTestSSHServer(t, "pw")
	host, port := srv.Addr()
	ctx := context.Background()
	base := DialOptions{Host: host, Port: port, Username: "u", Creds: Credentials{AuthType: "password", Password: "pw"}}

	// Unknown host key without trust: rejected before auth, fingerprint returned.
	_, err := Dial(ctx, base)
	var hk *HostKeyError
	if !errors.As(err, &hk) || !errors.Is(err, ErrHostKeyUntrusted) {
		t.Fatalf("untrusted dial err = %v", err)
	}
	if hk.Fingerprint != srv.Fingerprint() || hk.Algo == "" {
		t.Errorf("host key error = %+v, want fp %s", hk, srv.Fingerprint())
	}
	// Wrong password to an untrusted host must still report untrusted (creds
	// never sent / auth not attempted).
	bad := base
	bad.Creds = Credentials{AuthType: "password", Password: "wrong"}
	if _, err := Dial(ctx, bad); !errors.Is(err, ErrHostKeyUntrusted) {
		t.Errorf("untrusted + wrong password err = %v", err)
	}

	// Trust on first use succeeds and reports observed key.
	trusted := base
	trusted.TrustHostKey = true
	d, err := Dial(ctx, trusted)
	if err != nil {
		t.Fatalf("trusted dial: %v", err)
	}
	if d.Observed.Fingerprint != srv.Fingerprint() || d.Observed.Algo == "" {
		t.Errorf("observed = %+v", d.Observed)
	}
	_ = d.Client.Close()

	// Trusted fingerprint matching succeeds.
	match := base
	match.TrustedFingerprint = srv.Fingerprint()
	d, err = Dial(ctx, match)
	if err != nil {
		t.Fatalf("matching fingerprint dial: %v", err)
	}
	_ = d.Client.Close()

	// Wrong password with trusted fingerprint: auth error (not host key error).
	wrong := match
	wrong.Creds = Credentials{AuthType: "password", Password: "bad"}
	if _, err := Dial(ctx, wrong); err == nil || errors.Is(err, ErrHostKeyUntrusted) || errors.Is(err, ErrHostKeyMismatch) {
		t.Errorf("wrong password err = %v", err)
	}

	// Mismatched fingerprint: always rejected, even with TrustHostKey.
	srv.ReplaceHostKey()
	mismatch := match
	mismatch.TrustHostKey = true
	_, err = Dial(ctx, mismatch)
	hk = nil
	if !errors.As(err, &hk) || !errors.Is(err, ErrHostKeyMismatch) {
		t.Fatalf("mismatch dial err = %v", err)
	}
	if hk.Fingerprint != srv.Fingerprint() {
		t.Errorf("mismatch fingerprint = %q, want %q", hk.Fingerprint, srv.Fingerprint())
	}

	// Public key auth.
	keyPEM, pub := generateTestKeyPEM(t, "kp")
	srv.Authorized = pub
	keyOpts := DialOptions{
		Host: host, Port: port, Username: "u", TrustedFingerprint: srv.Fingerprint(),
		Creds: Credentials{AuthType: "key", PrivateKeyPEM: keyPEM, Passphrase: "kp"},
	}
	d, err = Dial(ctx, keyOpts)
	if err != nil {
		t.Fatalf("key auth dial: %v", err)
	}
	_ = d.Client.Close()
}

func TestDialContextCancelAndBadAddress(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err := Dial(ctx, DialOptions{Host: "127.0.0.1", Port: 1, Username: "u", Creds: Credentials{AuthType: "password", Password: "x"}, TrustHostKey: true})
	if err == nil {
		t.Error("dial with canceled context should fail")
	}
	if _, err := Dial(context.Background(), DialOptions{Host: "", Port: 22}); err == nil {
		t.Error("empty host should fail")
	}
}

func TestMFTPListStatMkdirRenameDelete(t *testing.T) {
	srv := newTestSSHServer(t, "pw")
	srv.WriteFile("b.txt", []byte("bbb"))
	srv.WriteFile("A.txt", []byte("a"))
	srv.WriteFile("sub/z.txt", []byte("zzz"))
	srv.WriteFile("sub/a.txt", []byte("aa"))
	srv.MkdirAll("empty")
	srv.Symlink("b.txt", "link.txt")
	host, port := srv.Addr()
	sess, err := OpenSession(context.Background(), DialOptions{
		Host: host, Port: port, Username: "u", TrustHostKey: true,
		Creds: Credentials{AuthType: "password", Password: "pw"},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer sess.Close()
	sf := sess.SFTP

	entries, truncated, err := sf.List(srv.Root)
	if err != nil {
		t.Fatal(err)
	}
	if truncated {
		t.Error("truncated should be false")
	}
	// Directories first, then case-insensitive by name.
	var names []string
	for _, e := range entries {
		names = append(names, e.Name)
		if e.IsDir != (e.Name == "sub" || e.Name == "empty") {
			t.Errorf("entry %q is_dir=%v", e.Name, e.IsDir)
		}
	}
	wantOrder := []string{"empty", "sub", "A.txt", "b.txt", "link.txt"}
	if strings.Join(names, ",") != strings.Join(wantOrder, ",") {
		t.Errorf("order = %v, want %v", names, wantOrder)
	}
	for _, e := range entries {
		if e.Name == "link.txt" && !e.IsSymlink {
			t.Error("link.txt should be marked is_symlink")
		}
	}

	// Stat: file, dir, missing.
	st, err := sf.Stat(srv.Root + "/b.txt")
	if err != nil || !st.Exists || st.IsDir || st.Size != 3 {
		t.Errorf("stat file = %+v err=%v", st, err)
	}
	st, err = sf.Stat(srv.Root + "/sub")
	if err != nil || !st.Exists || !st.IsDir {
		t.Errorf("stat dir = %+v err=%v", st, err)
	}
	st, err = sf.Stat(srv.Root + "/nope")
	if err != nil || st.Exists {
		t.Errorf("stat missing = %+v err=%v", st, err)
	}

	// Mkdir: new, then existing -> ErrExists.
	if err := sf.Mkdir(srv.Root + "/newdir"); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if err := sf.Mkdir(srv.Root + "/newdir"); !errors.Is(err, ErrExists) {
		t.Errorf("mkdir existing err = %v", err)
	}

	// Rename: target exists -> ErrExists; ok otherwise.
	if err := sf.Rename(srv.Root+"/b.txt", srv.Root+"/A.txt"); !errors.Is(err, ErrExists) {
		t.Errorf("rename onto existing err = %v", err)
	}
	if err := sf.Rename(srv.Root+"/b.txt", srv.Root+"/c.txt"); err != nil {
		t.Fatalf("rename: %v", err)
	}
	if _, err := os.Stat(srv.Root + "/c.txt"); err != nil {
		t.Errorf("renamed file missing: %v", err)
	}

	// Delete: non-empty dir without recursive -> ErrNotEmpty; file ok.
	if err := sf.Delete(srv.Root+"/sub", false); !errors.Is(err, ErrNotEmpty) {
		t.Errorf("delete non-empty dir err = %v", err)
	}
	srv.MkdirAll("sub/deep")
	srv.WriteFile("sub/deep/f.txt", []byte("x"))
	if err := sf.Delete(srv.Root+"/empty", false); err != nil {
		t.Errorf("delete empty dir: %v", err)
	}
	if err := sf.Delete(srv.Root+"/c.txt", false); err != nil {
		t.Errorf("delete file: %v", err)
	}

	// Upload: O_EXCL without overwrite, then conflict, then overwrite.
	p1, n, err := sf.Upload(context.Background(), srv.Root+"/sub", "up.bin", bytes.NewReader([]byte("hello")), false)
	if err != nil || n != 5 || p1 != srv.Root+"/sub/up.bin" {
		t.Fatalf("upload = %q %d err=%v", p1, n, err)
	}
	if got, _ := os.ReadFile(p1); string(got) != "hello" {
		t.Errorf("uploaded content = %q", got)
	}
	if _, _, err := sf.Upload(context.Background(), srv.Root+"/sub", "up.bin", bytes.NewReader([]byte("x")), false); !errors.Is(err, ErrExists) {
		t.Errorf("upload conflict err = %v", err)
	}
	if _, n, err := sf.Upload(context.Background(), srv.Root+"/sub", "up.bin", bytes.NewReader([]byte("hi!")), true); err != nil || n != 3 {
		t.Errorf("overwrite upload = %d err=%v", n, err)
	}
	// Upload failure removes the partial file.
	failCtx, cancel := context.WithCancel(context.Background())
	r := newCancelReader(failCtx)
	uploadDone := make(chan error, 1)
	go func() {
		_, _, err := sf.Upload(failCtx, srv.Root+"/sub", "partial.bin", r, false)
		uploadDone <- err
	}()
	r.ch <- []byte("abc")
	time.Sleep(50 * time.Millisecond)
	cancel()
	if err := <-uploadDone; !errors.Is(err, context.Canceled) {
		t.Errorf("canceled upload err = %v, want context.Canceled", err)
	}
	if _, err := os.Stat(srv.Root + "/sub/partial.bin"); !os.IsNotExist(err) {
		t.Errorf("partial upload should be removed, stat err=%v", err)
	}
	// OpenRead on a directory -> ErrNotDir.
	if _, err := sf.OpenRead(srv.Root + "/sub"); !errors.Is(err, ErrNotDir) {
		t.Errorf("open dir err = %v", err)
	}
	// Invalid upload names.
	for _, bad := range []string{"", "a/b", "..", "."} {
		if _, _, err := sf.Upload(context.Background(), srv.Root, bad, bytes.NewReader(nil), true); err == nil {
			t.Errorf("upload invalid name %q should fail", bad)
		}
	}
	// Delete tree recursive.
	if err := sf.Delete(srv.Root+"/sub", true); err != nil {
		t.Fatalf("delete recursive: %v", err)
	}
	if _, err := os.Stat(srv.Root + "/sub"); !os.IsNotExist(err) {
		t.Errorf("sub should be gone: %v", err)
	}
}

// cancelReader yields the chunks sent and blocks until its context is done.
type cancelReader struct {
	ctx context.Context
	ch  chan []byte
	buf []byte
}

func newCancelReader(ctx context.Context) *cancelReader {
	return &cancelReader{ctx: ctx, ch: make(chan []byte, 4)}
}

func (r *cancelReader) Read(p []byte) (int, error) {
	if len(r.buf) > 0 {
		n := copy(p, r.buf)
		r.buf = r.buf[n:]
		return n, nil
	}
	select {
	case <-r.ctx.Done():
		return 0, r.ctx.Err()
	case b := <-r.ch:
		n := copy(p, b)
		r.buf = b[n:]
		return n, nil
	}
}

func TestCleanRemotePath(t *testing.T) {
	if _, err := CleanRemotePath("/a\x00b"); err == nil {
		t.Error("NUL path should be rejected")
	}
	if p, err := CleanRemotePath(""); err != nil || p != "" {
		t.Errorf("empty = %q err=%v", p, err)
	}
	if p, err := CleanRemotePath("/a/./b/../c"); err != nil || p != "/a/c" {
		t.Errorf("clean = %q err=%v", p, err)
	}
}
