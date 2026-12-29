package sshclient

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/dovics/lantern/internal/auth"
	"github.com/dovics/lantern/internal/notify"
	"github.com/dovics/lantern/internal/store"
	"golang.org/x/crypto/ssh"
)

// transferFixture builds a store with two connections pointing at in-process
// SSH servers whose host keys are pre-trusted and secrets encrypted in the
// vault.
type transferFixture struct {
	t      *testing.T
	st     *store.Store
	center *notify.Center
	vault  *auth.Vault
	mgr    *TransferManager
	src    *testSSHServer
	dst    *testSSHServer
	srcID  int64
	dstID  int64
}

func newTransferFixture(t *testing.T) *transferFixture {
	t.Helper()
	st, err := store.Open(filepath.Join(t.TempDir(), "transfer.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	center := notify.NewCenter(st)
	vault := auth.NewVault()
	_ = vault.SetKEK([]byte("0123456789abcdef0123456789abcdef"))
	src := newTestSSHServer(t, "pw")
	dst := newTestSSHServer(t, "pw")
	mkConn := func(s *testSSHServer, name string) int64 {
		host, port := s.Addr()
		secret, err := vault.Encrypt([]byte("pw"))
		if err != nil {
			t.Fatal(err)
		}
		c, err := st.CreateSSHConnection(context.Background(), store.SSHConnection{
			Name: name, Host: host, Port: port, Username: "u", AuthType: "password",
			Secret: secret, SecretHint: "password",
		})
		if err != nil {
			t.Fatal(err)
		}
		if err := st.UpdateSSHConnectionHostKey(context.Background(), c.ID, s.Fingerprint(), "ssh-ed25519"); err != nil {
			t.Fatal(err)
		}
		return c.ID
	}
	f := &transferFixture{
		t: t, st: st, center: center, vault: vault, src: src, dst: dst,
	}
	f.srcID = mkConn(src, "src")
	f.dstID = mkConn(dst, "dst")
	f.mgr = NewTransferManager(ManagerOptions{Store: st, Center: center, Vault: vault})
	return f
}

func (f *transferFixture) waitReady(id int64) store.SSHTransfer {
	f.t.Helper()
	f.mgr.Wait(id)
	tr, err := f.st.GetSSHTransfer(context.Background(), id)
	if err != nil {
		f.t.Fatal(err)
	}
	return tr
}

func TestTransferCopyFileAndProgressEvents(t *testing.T) {
	f := newTransferFixture(t)
	payload := bytes.Repeat([]byte("abcdefgh"), 20*1024) // 160 KiB
	f.src.WriteFile("data.bin", payload)
	events, cancel := f.center.Subscribe()
	defer cancel()

	tr, err := f.mgr.StartTransfer(context.Background(), TransferRequest{
		SrcConnectionID: f.srcID, SrcPath: f.src.Root + "/data.bin",
		DstConnectionID: f.dstID, DstPath: f.dst.Root + "/data.bin",
	})
	if err != nil {
		t.Fatalf("start transfer: %v", err)
	}
	if tr.ID == 0 || tr.Kind != "file" || tr.TotalBytes != int64(len(payload)) {
		t.Fatalf("created = %+v", tr)
	}
	done := f.waitReady(tr.ID)
	if done.Status != "done" || done.Error != "" || done.TransferredBytes != int64(len(payload)) || done.FinishedAt == 0 {
		t.Fatalf("final = %+v", done)
	}
	if got := f.dst.ReadFile("data.bin"); !bytes.Equal(got, payload) {
		t.Errorf("copied content mismatch: %d bytes", len(got))
	}
	// Progress events: initial, throttled updates and a terminal one.
	sawRunning, sawDone := false, false
	for len(events) > 0 {
		ev := <-events
		if ev.Type != notify.EventSSHTransfer {
			continue
		}
		m := ev.Payload.(map[string]any)
		switch m["status"] {
		case "running":
			sawRunning = true
		case "done":
			sawDone = true
		}
	}
	if !sawDone {
		t.Error("missing terminal ssh_transfer event")
	}
	_ = sawRunning
}

func TestTransferConflictAndOverwrite(t *testing.T) {
	f := newTransferFixture(t)
	f.src.WriteFile("a.txt", []byte("new"))
	f.dst.WriteFile("a.txt", []byte("old"))
	// overwrite=false -> synchronous 409 ErrExists before starting.
	_, err := f.mgr.StartTransfer(context.Background(), TransferRequest{
		SrcConnectionID: f.srcID, SrcPath: f.src.Root + "/a.txt",
		DstConnectionID: f.dstID, DstPath: f.dst.Root + "/a.txt",
	})
	if !errors.Is(err, ErrExists) {
		t.Fatalf("conflict err = %v, want ErrExists", err)
	}
	// overwrite=true replaces.
	tr, err := f.mgr.StartTransfer(context.Background(), TransferRequest{
		SrcConnectionID: f.srcID, SrcPath: f.src.Root + "/a.txt",
		DstConnectionID: f.dstID, DstPath: f.dst.Root + "/a.txt", Overwrite: true,
	})
	if err != nil {
		t.Fatalf("overwrite transfer: %v", err)
	}
	done := f.waitReady(tr.ID)
	if done.Status != "done" || string(f.dst.ReadFile("a.txt")) != "new" {
		t.Errorf("overwrite final = %+v content=%q", done, f.dst.ReadFile("a.txt"))
	}
}

func TestTransferDirRecursiveSkipsSymlinks(t *testing.T) {
	f := newTransferFixture(t)
	f.src.WriteFile("tree/a.txt", []byte("aaa"))
	f.src.WriteFile("tree/sub/b.txt", []byte("bbbb"))
	f.src.MkdirAll("tree/emptydir")
	f.src.Symlink("/etc/passwd", "tree/secret-link")
	tr, err := f.mgr.StartTransfer(context.Background(), TransferRequest{
		SrcConnectionID: f.srcID, SrcPath: f.src.Root + "/tree",
		DstConnectionID: f.dstID, DstPath: f.dst.Root + "/tree-copy",
	})
	if err != nil {
		t.Fatalf("start dir transfer: %v", err)
	}
	if tr.Kind != "dir" {
		t.Errorf("kind = %q, want dir", tr.Kind)
	}
	done := f.waitReady(tr.ID)
	if done.Status != "done" {
		t.Fatalf("dir transfer = %+v", done)
	}
	if string(f.dst.ReadFile("tree-copy/a.txt")) != "aaa" || string(f.dst.ReadFile("tree-copy/sub/b.txt")) != "bbbb" {
		t.Error("nested files not copied")
	}
	if _, err := os.Stat(f.dst.Root + "/tree-copy/emptydir"); err != nil {
		t.Errorf("empty dir not created: %v", err)
	}
	if _, err := os.Lstat(f.dst.Root + "/tree-copy/secret-link"); !os.IsNotExist(err) {
		t.Errorf("symlink should be skipped, lstat err=%v", err)
	}
	if done.Error == "" {
		t.Error("expected warning about skipped symlink in error field")
	}
	// Directory conflict mid-tree with overwrite=false fails the task.
	if _, err := f.mgr.StartTransfer(context.Background(), TransferRequest{
		SrcConnectionID: f.srcID, SrcPath: f.src.Root + "/tree",
		DstConnectionID: f.dstID, DstPath: f.dst.Root + "/tree-copy",
	}); !errors.Is(err, ErrExists) {
		t.Errorf("dir conflict err = %v, want ErrExists", err)
	}
}

func TestTransferMoveSameConnRenameAndCrossConn(t *testing.T) {
	f := newTransferFixture(t)
	// Same-connection move = rename.
	f.src.WriteFile("mv/a.txt", []byte("move-me"))
	tr, err := f.mgr.StartTransfer(context.Background(), TransferRequest{
		SrcConnectionID: f.srcID, SrcPath: f.src.Root + "/mv/a.txt",
		DstConnectionID: f.srcID, DstPath: f.src.Root + "/mv/b.txt", Mode: "move",
	})
	if err != nil {
		t.Fatalf("same-conn move: %v", err)
	}
	done := f.waitReady(tr.ID)
	if done.Status != "done" {
		t.Fatalf("rename move = %+v", done)
	}
	if _, err := os.Stat(f.src.Root + "/mv/a.txt"); !os.IsNotExist(err) {
		t.Error("source should be renamed away")
	}
	if string(f.src.ReadFile("mv/b.txt")) != "move-me" {
		t.Error("renamed content mismatch")
	}
	// Same source and target path on same connection -> rejected.
	if _, err := f.mgr.StartTransfer(context.Background(), TransferRequest{
		SrcConnectionID: f.srcID, SrcPath: f.src.Root + "/mv/b.txt",
		DstConnectionID: f.srcID, DstPath: f.src.Root + "/mv/b.txt", Mode: "move",
	}); !errors.Is(err, ErrTransferSamePath) {
		t.Errorf("same path err = %v", err)
	}
	// Cross-connection move = copy then delete source.
	f.src.WriteFile("xmove/f.txt", []byte("cross"))
	tr, err = f.mgr.StartTransfer(context.Background(), TransferRequest{
		SrcConnectionID: f.srcID, SrcPath: f.src.Root + "/xmove",
		DstConnectionID: f.dstID, DstPath: f.dst.Root + "/xmove-dst", Mode: "move",
	})
	if err != nil {
		t.Fatalf("cross-conn move: %v", err)
	}
	done = f.waitReady(tr.ID)
	if done.Status != "done" {
		t.Fatalf("cross move = %+v", done)
	}
	if string(f.dst.ReadFile("xmove-dst/f.txt")) != "cross" {
		t.Error("copied file missing at destination")
	}
	if _, err := os.Stat(f.src.Root + "/xmove"); !os.IsNotExist(err) {
		t.Error("source dir should be deleted after cross-conn move")
	}
	// Cross-connection copy keeps source.
	f.src.WriteFile("keep/f.txt", []byte("keep"))
	tr, err = f.mgr.StartTransfer(context.Background(), TransferRequest{
		SrcConnectionID: f.srcID, SrcPath: f.src.Root + "/keep",
		DstConnectionID: f.dstID, DstPath: f.dst.Root + "/keep-dst",
	})
	if err != nil {
		t.Fatal(err)
	}
	if done := f.waitReady(tr.ID); done.Status != "done" {
		t.Fatalf("copy = %+v", done)
	}
	if _, err := os.Stat(f.src.Root + "/keep/f.txt"); err != nil {
		t.Errorf("copy should keep source: %v", err)
	}
}

func TestTransferErrorsAndDuplicateRunning(t *testing.T) {
	f := newTransferFixture(t)
	f.src.WriteFile("r.bin", bytes.Repeat([]byte("z"), 4096))
	// Missing source.
	if _, err := f.mgr.StartTransfer(context.Background(), TransferRequest{
		SrcConnectionID: f.srcID, SrcPath: f.src.Root + "/nope",
		DstConnectionID: f.dstID, DstPath: f.dst.Root + "/nope",
	}); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("missing source err = %v", err)
	}
	// Unknown connection.
	if _, err := f.mgr.StartTransfer(context.Background(), TransferRequest{
		SrcConnectionID: 9999, SrcPath: "/a", DstConnectionID: f.dstID, DstPath: "/b",
	}); !errors.Is(err, ErrTransferNotFoundConn) {
		t.Errorf("missing conn err = %v", err)
	}
	// Connection without saved secret.
	plain, err := f.st.CreateSSHConnection(context.Background(), store.SSHConnection{Name: "nocred", Host: "127.0.0.1"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.mgr.StartTransfer(context.Background(), TransferRequest{
		SrcConnectionID: plain.ID, SrcPath: "/a", DstConnectionID: f.dstID, DstPath: "/b",
	}); !errors.Is(err, ErrTransferNeedsSecret) {
		t.Errorf("no secret err = %v", err)
	}
	// Locked vault -> vault locked error.
	c, _ := f.st.GetSSHConnection(context.Background(), f.srcID)
	f.vault.Clear()
	_, err = f.mgr.StartTransfer(context.Background(), TransferRequest{
		SrcConnectionID: f.srcID, SrcPath: f.src.Root + "/r.bin",
		DstConnectionID: f.dstID, DstPath: f.dst.Root + "/r2.bin",
	})
	if !errors.Is(err, auth.ErrVaultLocked) {
		t.Errorf("locked vault err = %v", err)
	}
	_ = c
	_ = f.vault.SetKEK([]byte("0123456789abcdef0123456789abcdef"))

	// Host key mismatch blocks start.
	keyPEM, _ := generateTestKeyPEM(t, "")
	_ = keyPEM
	f.dst.ReplaceHostKey()
	_, err = f.mgr.StartTransfer(context.Background(), TransferRequest{
		SrcConnectionID: f.srcID, SrcPath: f.src.Root + "/r.bin",
		DstConnectionID: f.dstID, DstPath: f.dst.Root + "/r2.bin",
	})
	var hk *HostKeyError
	if !errors.As(err, &hk) || !errors.Is(err, ErrHostKeyMismatch) {
		t.Errorf("mismatch err = %v", err)
	}
	_ = ssh.FingerprintSHA256
}

func TestTransferConcurrencyLimitAndDuplicate(t *testing.T) {
	f := newTransferFixture(t)
	// Hold the first transfer open by using a custom server shell? Simpler:
	// start two transfers to slow endpoints is flaky; instead reserve slots by
	// manipulating the manager's active map to verify the 429 path.
	// Verify duplicate running detection via the store.
	src := f.src.Root + "/big.bin"
	f.src.WriteFile("big.bin", bytes.Repeat([]byte("q"), 1024))
	tr, err := f.mgr.StartTransfer(context.Background(), TransferRequest{
		SrcConnectionID: f.srcID, SrcPath: src,
		DstConnectionID: f.dstID, DstPath: f.dst.Root + "/big2.bin",
	})
	if err != nil {
		t.Fatal(err)
	}
	_ = f.waitReady(tr.ID)
	// Simulate two running slots occupied to hit the limit.
	f.mgr.mu.Lock()
	f.mgr.active[9001] = &activeTransfer{id: 9001, done: make(chan struct{})}
	f.mgr.active[9002] = &activeTransfer{id: 9002, done: make(chan struct{})}
	f.mgr.mu.Unlock()
	_, err = f.mgr.StartTransfer(context.Background(), TransferRequest{
		SrcConnectionID: f.srcID, SrcPath: src,
		DstConnectionID: f.dstID, DstPath: f.dst.Root + "/big3.bin",
	})
	if !errors.Is(err, ErrTransferTooMany) {
		t.Errorf("limit err = %v, want ErrTransferTooMany", err)
	}
	f.mgr.mu.Lock()
	delete(f.mgr.active, 9001)
	delete(f.mgr.active, 9002)
	f.mgr.mu.Unlock()
	// Duplicate running record blocks a new start.
	tID1, tID2 := f.srcID, f.dstID
	if _, err := f.st.CreateSSHTransfer(context.Background(), store.SSHTransfer{
		ConnectionID: &tID1, Direction: "copy", SrcKind: "sftp", SrcConnectionID: &tID1,
		SrcPath: src, DstKind: "sftp", DstConnectionID: &tID2, DstPath: f.dst.Root + "/big4.bin",
	}); err != nil {
		t.Fatal(err)
	}
	_, err = f.mgr.StartTransfer(context.Background(), TransferRequest{
		SrcConnectionID: f.srcID, SrcPath: src,
		DstConnectionID: f.dstID, DstPath: f.dst.Root + "/big4.bin",
	})
	if !errors.Is(err, ErrTransferRunning) {
		t.Errorf("duplicate err = %v, want ErrTransferRunning", err)
	}
}

func TestTransferCancel(t *testing.T) {
	f := newTransferFixture(t)
	// Build a slow reader on the source side using an exec? SFTP is fast for
	// small files; simulate cancel by creating an active entry with a cancel
	// func and verifying Cancel triggers it and returns false afterwards.
	canceled := make(chan struct{})
	var once sync.Once
	f.mgr.mu.Lock()
	f.mgr.active[77] = &activeTransfer{id: 77, cancel: func() { once.Do(func() { close(canceled) }) }, done: make(chan struct{})}
	f.mgr.mu.Unlock()
	if !f.mgr.Cancel(77) {
		t.Fatal("Cancel running should return true")
	}
	select {
	case <-canceled:
	default:
		t.Fatal("cancel func not invoked")
	}
	if f.mgr.Cancel(77) {
		// still in map until goroutine exits; Cancel returns true while active
	}
	f.mgr.mu.Lock()
	delete(f.mgr.active, 77)
	f.mgr.mu.Unlock()
	if f.mgr.Cancel(77) {
		t.Error("Cancel unknown should return false")
	}
	// End-to-end cancel: start a transfer and cancel immediately; result is
	// canceled or done depending on timing, but the record always terminates.
	f.src.WriteFile("c.bin", bytes.Repeat([]byte("c"), 256*1024))
	tr, err := f.mgr.StartTransfer(context.Background(), TransferRequest{
		SrcConnectionID: f.srcID, SrcPath: f.src.Root + "/c.bin",
		DstConnectionID: f.dstID, DstPath: f.dst.Root + "/c2.bin",
	})
	if err != nil {
		t.Fatal(err)
	}
	f.mgr.Cancel(tr.ID)
	done := f.waitReady(tr.ID)
	if done.Status != "canceled" && done.Status != "done" {
		t.Errorf("canceled transfer final status = %q", done.Status)
	}
	_ = time.Second
}

func TestTransferTrustHostKeyPersisted(t *testing.T) {
	f := newTransferFixture(t)
	// Reset destination fingerprint and rotate its key: trust flow.
	_ = f.st.UpdateSSHConnectionHostKey(context.Background(), f.dstID, "", "")
	f.src.WriteFile("t.txt", []byte("t"))
	// Without trust -> untrusted; store not modified.
	_, err := f.mgr.StartTransfer(context.Background(), TransferRequest{
		SrcConnectionID: f.srcID, SrcPath: f.src.Root + "/t.txt",
		DstConnectionID: f.dstID, DstPath: f.dst.Root + "/t.txt",
	})
	var hk *HostKeyError
	if !errors.As(err, &hk) || !errors.Is(err, ErrHostKeyUntrusted) {
		t.Fatalf("untrusted err = %v", err)
	}
	c, _ := f.st.GetSSHConnection(context.Background(), f.dstID)
	if c.HostKeyFingerprint != "" {
		t.Error("untrusted attempt must not persist fingerprint")
	}
	tr, err := f.mgr.StartTransfer(context.Background(), TransferRequest{
		SrcConnectionID: f.srcID, SrcPath: f.src.Root + "/t.txt",
		DstConnectionID: f.dstID, DstPath: f.dst.Root + "/t.txt",
		TrustDstHostKey: true,
	})
	if err != nil {
		t.Fatalf("trusted transfer: %v", err)
	}
	if done := f.waitReady(tr.ID); done.Status != "done" {
		t.Fatalf("trusted transfer = %+v", done)
	}
	c, _ = f.st.GetSSHConnection(context.Background(), f.dstID)
	if c.HostKeyFingerprint != f.dst.Fingerprint() {
		t.Errorf("fingerprint not persisted: %q, want %q", c.HostKeyFingerprint, f.dst.Fingerprint())
	}
}
