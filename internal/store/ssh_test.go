package store

import (
	"context"
	"errors"
	"path/filepath"
	"testing"

	"github.com/dovics/lantern/internal/scanner"
)

func TestMigration0015UpgradesV14DBWithData(t *testing.T) {
	path := filepath.Join(t.TempDir(), "v14.db")
	st, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	dev, err := st.UpsertDevice(ctx, scanner.Device{MAC: "00:e0:fc:00:00:01", IP: "192.168.1.1", Hostname: "HGW", IsGateway: true, Type: scanner.TypeRouter, Online: true})
	if err != nil {
		t.Fatal(err)
	}
	// Roll back to v14: drop the 0015 artifacts and their migration row.
	for _, q := range []string{
		`DROP TABLE ssh_transfers`,
		`DROP TABLE ssh_connections`,
		`DROP TABLE auth_sessions`,
		`DROP TABLE auth_users`,
		`DELETE FROM schema_migrations WHERE version = 15`,
	} {
		if _, err := st.DB().Exec(q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}

	st2, err := Open(path)
	if err != nil {
		t.Fatalf("reopen v14 db: %v", err)
	}
	var version int
	if err := st2.DB().QueryRow(`SELECT MAX(version) FROM schema_migrations`).Scan(&version); err != nil {
		t.Fatal(err)
	}
	if version != 15 {
		t.Fatalf("schema version = %d, want 15", version)
	}
	got, err := st2.GetDevice(ctx, dev.ID)
	if err != nil || got.MAC != "00:e0:fc:00:00:01" {
		t.Errorf("device lost: %+v err=%v", got, err)
	}
	if rows, err := st2.DB().Query(`PRAGMA foreign_key_check`); err != nil {
		t.Fatal(err)
	} else {
		if rows.Next() {
			t.Error("foreign_key_check reported a violation after upgrade")
		}
		rows.Close()
	}
	// New tables are usable: connection tied to the existing device, auth row,
	// session, transfer referencing the connection.
	conn, err := st2.CreateSSHConnection(ctx, SSHConnection{
		DeviceID: &dev.ID, Name: "路由", Port: 22, Username: "root", AuthType: "password",
	})
	if err != nil || conn.ID == 0 {
		t.Fatalf("create connection after upgrade: %+v err=%v", conn, err)
	}
	if _, err := st2.CreateAuthUser(ctx, "$argon2id$x", []byte("0123456789abcdef")); err != nil {
		t.Fatalf("create auth user after upgrade: %v", err)
	}
	if _, err := st2.CreateAuthSession(ctx, "hash1", 100, 200); err != nil {
		t.Fatalf("create auth session after upgrade: %v", err)
	}
	if _, err := st2.CreateSSHTransfer(ctx, SSHTransfer{
		ConnectionID: &conn.ID, Direction: "copy", SrcKind: "sftp", SrcConnectionID: &conn.ID,
		SrcPath: "/a", DstKind: "sftp", DstConnectionID: &conn.ID, DstPath: "/b",
	}); err != nil {
		t.Fatalf("create transfer after upgrade: %v", err)
	}
	if err := st2.Close(); err != nil {
		t.Fatal(err)
	}
	// Reopen again: idempotent, single migration row.
	st3, err := Open(path)
	if err != nil {
		t.Fatalf("second reopen: %v", err)
	}
	defer st3.Close()
	var n int
	if err := st3.DB().QueryRow(`SELECT COUNT(*) FROM schema_migrations WHERE version = 15`).Scan(&n); err != nil || n != 1 {
		t.Fatalf("migration 15 rows = %d err=%v", n, err)
	}
	if rows, err := st3.DB().Query(`PRAGMA foreign_key_check`); err != nil {
		t.Fatal(err)
	} else {
		if rows.Next() {
			t.Error("foreign_key_check reported a violation on second open")
		}
		rows.Close()
	}
}

func TestSSHConnectionsCRUDAndDeviceDeleteSetNull(t *testing.T) {
	st := newTestStore(t)
	ctx := context.Background()
	dev, err := st.UpsertDevice(ctx, scanner.Device{MAC: "aa:bb:cc:00:00:11", IP: "192.168.1.47", Online: true})
	if err != nil {
		t.Fatal(err)
	}
	c, err := st.CreateSSHConnection(ctx, SSHConnection{
		DeviceID: &dev.ID, Name: "nas", Host: "", Port: 2222, Username: "admin", AuthType: "key",
		Secret: []byte{1, 2, 3, 4}, SecretHint: "ed25519", DefaultDir: "/data", Note: "n",
	})
	if err != nil {
		t.Fatal(err)
	}
	if c.ID == 0 || c.CreatedAt == 0 || c.DeviceID == nil || *c.DeviceID != dev.ID {
		t.Fatalf("create = %+v", c)
	}
	if c.TerminalType != "xterm-256color" {
		t.Errorf("terminal_type = %q", c.TerminalType)
	}
	got, err := st.GetSSHConnection(ctx, c.ID)
	if err != nil || len(got.Secret) != 4 || got.SecretHint != "ed25519" || got.Port != 2222 {
		t.Fatalf("get = %+v err=%v", got, err)
	}
	// Partial update: absent fields stay.
	newName := "nas2"
	c2, err := st.UpdateSSHConnection(ctx, c.ID, SSHConnectionPatch{Name: &newName})
	if err != nil || c2.Name != "nas2" || len(c2.Secret) != 4 || c2.Username != "admin" || c2.DefaultDir != "/data" {
		t.Fatalf("partial update = %+v err=%v", c2, err)
	}
	// Clear secret.
	c3, err := st.UpdateSSHConnection(ctx, c.ID, SSHConnectionPatch{ClearSecret: true})
	if err != nil || c3.Secret != nil || c3.SecretHint != "" || c3.Name != "nas2" {
		t.Fatalf("clear secret = %+v err=%v", c3, err)
	}
	// Replace secret.
	hint := "password"
	c4, err := st.UpdateSSHConnection(ctx, c.ID, SSHConnectionPatch{Secret: []byte("cipher"), SecretHint: &hint})
	if err != nil || string(c4.Secret) != "cipher" || c4.SecretHint != "password" {
		t.Fatalf("replace secret = %+v err=%v", c4, err)
	}
	// Host key update.
	if err := st.UpdateSSHConnectionHostKey(ctx, c.ID, "SHA256:abc", "ssh-ed25519"); err != nil {
		t.Fatal(err)
	}
	c5, _ := st.GetSSHConnection(ctx, c.ID)
	if c5.HostKeyFingerprint != "SHA256:abc" || c5.HostKeyAlgo != "ssh-ed25519" {
		t.Errorf("host key = %+v", c5)
	}
	// Detach device.
	var nilDev *int64
	c6, err := st.UpdateSSHConnection(ctx, c.ID, SSHConnectionPatch{DeviceID: &nilDev, Host: strPtrStore("10.0.0.5")})
	if err != nil || c6.DeviceID != nil || c6.Host != "10.0.0.5" {
		t.Fatalf("detach = %+v err=%v", c6, err)
	}
	// Reattach then delete device -> device_id set NULL, row kept.
	if _, err := st.UpdateSSHConnection(ctx, c.ID, SSHConnectionPatch{DeviceID: &[]*int64{&dev.ID}[0]}); err != nil {
		t.Fatal(err)
	}
	if err := st.DeleteDevice(ctx, dev.ID); err != nil {
		t.Fatal(err)
	}
	c7, err := st.GetSSHConnection(ctx, c.ID)
	if err != nil || c7.DeviceID != nil {
		t.Fatalf("after device delete: %+v err=%v", c7, err)
	}
	list, err := st.ListSSHConnections(ctx)
	if err != nil || len(list) != 1 {
		t.Fatalf("list = %+v err=%v", list, err)
	}
	if err := st.DeleteSSHConnection(ctx, c.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := st.GetSSHConnection(ctx, c.ID); err != ErrNotFound {
		t.Errorf("get deleted err = %v, want ErrNotFound", err)
	}
	if err := st.DeleteSSHConnection(ctx, c.ID); !errors.Is(err, ErrNotFound) {
		t.Errorf("delete missing err = %v, want ErrNotFound", err)
	}
}

func strPtrStore(s string) *string { return &s }

func TestSSHTransfersCRUDAndRestartRecovery(t *testing.T) {
	st := newTestStore(t)
	ctx := context.Background()
	c1, _ := st.CreateSSHConnection(ctx, SSHConnection{Name: "a", Host: "192.168.1.1"})
	c2, _ := st.CreateSSHConnection(ctx, SSHConnection{Name: "b", Host: "192.168.1.16"})
	t1, err := st.CreateSSHTransfer(ctx, SSHTransfer{
		ConnectionID: &c1.ID, Direction: "copy", SrcKind: "sftp", SrcConnectionID: &c1.ID, SrcPath: "/x",
		DstKind: "sftp", DstConnectionID: &c2.ID, DstPath: "/y", Kind: "dir", TotalBytes: 100,
	})
	if err != nil || t1.ID == 0 || t1.Status != "running" {
		t.Fatalf("create transfer = %+v err=%v", t1, err)
	}
	running, err := st.HasRunningSSHTransfer(ctx, &c1.ID, "/x", &c2.ID, "/y")
	if err != nil || !running {
		t.Fatalf("has running = %v err=%v", running, err)
	}
	if running, _ := st.HasRunningSSHTransfer(ctx, &c1.ID, "/other", &c2.ID, "/y"); running {
		t.Error("different source path should not match running transfer")
	}
	t1.TransferredBytes = 50
	t1.Status = "done"
	t1.FinishedAt = 123
	if err := st.UpdateSSHTransfer(ctx, t1); err != nil {
		t.Fatal(err)
	}
	got, err := st.GetSSHTransfer(ctx, t1.ID)
	if err != nil || got.Status != "done" || got.TransferredBytes != 50 || got.Kind != "dir" || got.FinishedAt != 123 {
		t.Fatalf("get transfer = %+v err=%v", got, err)
	}
	if running, _ := st.HasRunningSSHTransfer(ctx, &c1.ID, "/x", &c2.ID, "/y"); running {
		t.Error("finished transfer should not count as running")
	}
	// A stale running row gets failed on restart recovery.
	t2, _ := st.CreateSSHTransfer(ctx, SSHTransfer{
		ConnectionID: &c1.ID, Direction: "move", SrcKind: "sftp", SrcConnectionID: &c1.ID, SrcPath: "/m",
		DstKind: "sftp", DstConnectionID: &c1.ID, DstPath: "/n",
	})
	n, err := st.FailRunningTransfers(ctx)
	if err != nil || n != 1 {
		t.Fatalf("FailRunningTransfers = %d err=%v, want 1", n, err)
	}
	t2b, _ := st.GetSSHTransfer(ctx, t2.ID)
	if t2b.Status != "failed" || t2b.Error != "服务重启，传输中断" || t2b.FinishedAt == 0 {
		t.Errorf("recovered transfer = %+v", t2b)
	}
	if n, _ := st.FailRunningTransfers(ctx); n != 0 {
		t.Errorf("second FailRunningTransfers = %d, want 0", n)
	}
	list, err := st.ListSSHTransfers(ctx, 20)
	if err != nil || len(list) != 2 || list[0].ID != t2.ID {
		t.Fatalf("list = %+v err=%v", list, err)
	}
	if err := st.DeleteSSHTransfer(ctx, t1.ID); err != nil {
		t.Fatal(err)
	}
	if err := st.DeleteSSHTransfer(ctx, t1.ID); !errors.Is(err, ErrNotFound) {
		t.Errorf("delete missing err = %v", err)
	}
}
