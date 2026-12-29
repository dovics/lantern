package store

import (
	"context"
	"testing"
)

func TestAuthUserAndSessionCRUD(t *testing.T) {
	st := newTestStore(t)
	ctx := context.Background()
	if _, err := st.GetAuthUser(ctx); err != ErrNotFound {
		t.Fatalf("get missing user err = %v, want ErrNotFound", err)
	}
	salt := []byte("0123456789abcdef")
	u, err := st.CreateAuthUser(ctx, "$argon2id$v=19$m=1,t=1,p=1$c2FsdA$aGFzaA", salt)
	if err != nil || u.ID != 1 || u.CreatedAt == 0 {
		t.Fatalf("create user = %+v err=%v", u, err)
	}
	if _, err := st.CreateAuthUser(ctx, "x", salt); err == nil {
		t.Error("second CreateAuthUser should fail")
	}
	got, err := st.GetAuthUser(ctx)
	if err != nil || got.PasswordHash != u.PasswordHash || string(got.KdfSalt) != string(salt) {
		t.Fatalf("get user = %+v err=%v", got, err)
	}
	if err := st.UpdateAuthPassword(ctx, "newhash", []byte("fedcba9876543210")); err != nil {
		t.Fatal(err)
	}
	got, _ = st.GetAuthUser(ctx)
	if got.PasswordHash != "newhash" || string(got.KdfSalt) != "fedcba9876543210" {
		t.Errorf("updated user = %+v", got)
	}

	s1, err := st.CreateAuthSession(ctx, "h1", 1000, 2000)
	if err != nil || s1.ID == 0 || s1.LastSeenAt != 1000 {
		t.Fatalf("create session = %+v err=%v", s1, err)
	}
	s2, _ := st.CreateAuthSession(ctx, "h2", 1000, 2000)
	gs, err := st.GetAuthSession(ctx, "h1")
	if err != nil || gs.ID != s1.ID {
		t.Fatalf("get session = %+v err=%v", gs, err)
	}
	if err := st.TouchAuthSession(ctx, s1.ID, 1500, 0); err != nil {
		t.Fatal(err)
	}
	gs, _ = st.GetAuthSession(ctx, "h1")
	if gs.LastSeenAt != 1500 || gs.ExpiresAt != 2000 {
		t.Errorf("touch = %+v", gs)
	}
	if err := st.TouchAuthSession(ctx, s1.ID, 1600, 3000); err != nil {
		t.Fatal(err)
	}
	gs, _ = st.GetAuthSession(ctx, "h1")
	if gs.ExpiresAt != 3000 {
		t.Errorf("touch extend = %+v", gs)
	}
	if err := st.DeleteOtherAuthSessions(ctx, s1.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := st.GetAuthSession(ctx, "h2"); err != ErrNotFound {
		t.Errorf("h2 should be deleted, err=%v", err)
	}
	if _, err := st.GetAuthSession(ctx, "h1"); err != nil {
		t.Errorf("h1 should remain: %v", err)
	}
	_ = s2
	if err := st.DeleteExpiredAuthSessions(ctx, 3500); err != nil {
		t.Fatal(err)
	}
	if _, err := st.GetAuthSession(ctx, "h1"); err != ErrNotFound {
		t.Errorf("expired session should be purged, err=%v", err)
	}
}

func TestResetAuthClearsUsersSessionsAndSecrets(t *testing.T) {
	st := newTestStore(t)
	ctx := context.Background()
	if _, err := st.CreateAuthUser(ctx, "hash", []byte("0123456789abcdef")); err != nil {
		t.Fatal(err)
	}
	if _, err := st.CreateAuthSession(ctx, "h1", 1, 2); err != nil {
		t.Fatal(err)
	}
	c, err := st.CreateSSHConnection(ctx, SSHConnection{
		Name: "a", Host: "192.168.1.1", AuthType: "password", Secret: []byte("cipher"), SecretHint: "password",
	})
	if err != nil {
		t.Fatal(err)
	}
	n, err := st.ResetAuth(ctx)
	if err != nil || n != 1 {
		t.Fatalf("ResetAuth = %d err=%v, want 1", n, err)
	}
	if _, err := st.GetAuthUser(ctx); err != ErrNotFound {
		t.Errorf("user should be gone, err=%v", err)
	}
	if _, err := st.GetAuthSession(ctx, "h1"); err != ErrNotFound {
		t.Errorf("session should be gone, err=%v", err)
	}
	got, err := st.GetSSHConnection(ctx, c.ID)
	if err != nil {
		t.Fatalf("connection should remain: %v", err)
	}
	if got.Secret != nil || got.SecretHint != "" {
		t.Errorf("secret should be cleared: secret=%v hint=%q", got.Secret, got.SecretHint)
	}
	if got.Host != "192.168.1.1" {
		t.Errorf("connection config should be preserved: %+v", got)
	}
	// Idempotent when nothing to reset.
	if n, err := st.ResetAuth(ctx); err != nil || n != 0 {
		t.Errorf("second ResetAuth = %d err=%v", n, err)
	}
}
