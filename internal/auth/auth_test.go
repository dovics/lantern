package auth

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/dovics/lantern/internal/store"
)

func TestHashAndVerifyPassword(t *testing.T) {
	h, err := HashPassword("correct horse battery staple")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(h, "$argon2id$v=19$m=65536,t=3,p=2$") {
		t.Fatalf("hash format = %q", h)
	}
	parts := strings.Split(h, "$")
	if len(parts) != 6 {
		t.Fatalf("hash parts = %d: %q", len(parts), h)
	}
	ok, err := VerifyPassword(h, "correct horse battery staple")
	if err != nil || !ok {
		t.Fatalf("verify correct = %v err=%v", ok, err)
	}
	ok, err = VerifyPassword(h, "wrong")
	if err != nil || ok {
		t.Fatalf("verify wrong = %v err=%v", ok, err)
	}
	// Random salt -> different hashes for the same password.
	h2, _ := HashPassword("correct horse battery staple")
	if h == h2 {
		t.Error("two hashes of the same password should differ (random salt)")
	}
	if _, err := VerifyPassword("not-a-hash", "x"); !errors.Is(err, ErrInvalidHash) {
		t.Errorf("invalid hash err = %v", err)
	}
}

func TestDeriveKEK(t *testing.T) {
	salt, _ := GenerateSalt()
	k1 := DeriveKEK("pw", salt)
	k2 := DeriveKEK("pw", salt)
	k3 := DeriveKEK("pw2", salt)
	if len(k1) != 32 || string(k1) != string(k2) {
		t.Fatal("KEK derivation not deterministic / wrong length")
	}
	if string(k1) == string(k3) {
		t.Error("different passwords produced the same KEK")
	}
}

func TestVaultEncryptDecryptAndLock(t *testing.T) {
	v := NewVault()
	if !v.Locked() {
		t.Fatal("new vault should be locked")
	}
	if _, err := v.Encrypt([]byte("secret")); !errors.Is(err, ErrVaultLocked) {
		t.Fatalf("encrypt locked err = %v", err)
	}
	kek := DeriveKEK("pw", []byte("0123456789abcdef"))
	if err := v.SetKEK(kek[:16]); err == nil {
		t.Error("short KEK should be rejected")
	}
	if err := v.SetKEK(kek); err != nil {
		t.Fatal(err)
	}
	if v.Locked() {
		t.Fatal("vault should be unlocked")
	}
	ct, err := v.Encrypt([]byte("hello-credential"))
	if err != nil {
		t.Fatal(err)
	}
	// Layout: nonce(12) || ct || tag(16).
	if len(ct) != 12+len("hello-credential")+16 {
		t.Errorf("ciphertext length = %d", len(ct))
	}
	if strings.Contains(string(ct), "hello-credential") {
		t.Error("plaintext leaked into ciphertext")
	}
	pt, err := v.Decrypt(ct)
	if err != nil || string(pt) != "hello-credential" {
		t.Fatalf("decrypt = %q err=%v", pt, err)
	}
	// Tampered ciphertext must fail.
	ct2, _ := v.Encrypt([]byte("x"))
	ct2[len(ct2)-1] ^= 1
	if _, err := v.Decrypt(ct2); err == nil {
		t.Error("tampered ciphertext should fail to decrypt")
	}
	if _, err := v.Decrypt([]byte("short")); err == nil {
		t.Error("short ciphertext should fail")
	}
	// Wrong KEK fails.
	v.Clear()
	if !v.Locked() {
		t.Fatal("vault should be locked after Clear")
	}
	other := DeriveKEK("other", []byte("0123456789abcdef"))
	_ = v.SetKEK(other)
	if _, err := v.Decrypt(ct); err == nil {
		t.Error("decrypt with wrong KEK should fail")
	}
	// Concurrent use is safe.
	v2 := NewVault()
	_ = v2.SetKEK(kek)
	done := make(chan struct{})
	for i := 0; i < 8; i++ {
		go func() {
			defer func() { done <- struct{}{} }()
			for j := 0; j < 50; j++ {
				c, err := v2.Encrypt([]byte("data"))
				if err != nil {
					continue
				}
				if p, err := v2.Decrypt(c); err != nil || string(p) != "data" {
					t.Errorf("roundtrip failed: %q %v", p, err)
				}
			}
		}()
	}
	for i := 0; i < 8; i++ {
		<-done
	}
}

func TestRateLimiter(t *testing.T) {
	now := time.Unix(1000, 0)
	l := NewRateLimiter(5, 15*time.Minute)
	l.now = func() time.Time { return now }
	for i := 0; i < 5; i++ {
		if ok, _ := l.Allow("1.2.3.4"); !ok {
			t.Fatalf("attempt %d should be allowed", i)
		}
		l.Fail("1.2.3.4")
	}
	ok, retry := l.Allow("1.2.3.4")
	if ok {
		t.Fatal("6th attempt should be blocked")
	}
	if retry < 14*time.Minute || retry > 15*time.Minute {
		t.Errorf("retry after = %s", retry)
	}
	// Other IPs are unaffected.
	if ok, _ := l.Allow("5.6.7.8"); !ok {
		t.Error("other IP should be allowed")
	}
	// Window rolls over after 15 minutes.
	now = now.Add(15*time.Minute + time.Second)
	if ok, _ := l.Allow("1.2.3.4"); !ok {
		t.Error("attempt after window should be allowed")
	}
	// Success clears the counter.
	l.Fail("1.2.3.4")
	l.Success("1.2.3.4")
	for i := 0; i < 5; i++ {
		if ok, _ := l.Allow("1.2.3.4"); !ok {
			t.Fatalf("after success attempt %d should be allowed", i)
		}
		l.Fail("1.2.3.4")
	}
}

func TestSessionManagerLifecycle(t *testing.T) {
	st, err := store.Open(filepath.Join(t.TempDir(), "s.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	ctx := context.Background()
	now := time.Unix(1_000_000, 0)
	m := NewSessionManager(st, 100*time.Hour)
	m.SetClock(func() time.Time { return now })

	tok, exp, err := m.Create(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if tok == "" || !exp.Equal(now.Add(100*time.Hour)) {
		t.Fatalf("create token=%q exp=%v", tok, exp)
	}
	// Store keeps only the hash, never the raw token.
	if _, err := st.GetAuthSession(ctx, tok); err == nil {
		t.Error("raw token must not be stored as token_hash")
	}
	sess, err := m.Validate(ctx, tok)
	if err != nil || sess.ID == 0 {
		t.Fatalf("validate = %+v err=%v", sess, err)
	}
	if _, err := m.Validate(ctx, "bogus"); !errors.Is(err, ErrSessionInvalid) {
		t.Errorf("bogus token err = %v", err)
	}
	// Sliding renewal: past half TTL extends expires_at.
	now = now.Add(60 * time.Hour)
	sess, err = m.Validate(ctx, tok)
	if err != nil {
		t.Fatal(err)
	}
	if want := now.Add(100 * time.Hour).Unix(); sess.ExpiresAt != want {
		t.Errorf("renewed expires_at = %d, want %d", sess.ExpiresAt, want)
	}
	// Expired session is invalid.
	now = now.Add(101 * time.Hour)
	if _, err := m.Validate(ctx, tok); !errors.Is(err, ErrSessionInvalid) {
		t.Errorf("expired token err = %v", err)
	}

	// Revoke other sessions.
	t1, _, _ := m.Create(ctx)
	t2, _, _ := m.Create(ctx)
	if err := m.RevokeOtherThan(ctx, t1); err != nil {
		t.Fatal(err)
	}
	if _, err := m.Validate(ctx, t2); !errors.Is(err, ErrSessionInvalid) {
		t.Errorf("t2 should be revoked: %v", err)
	}
	if _, err := m.Validate(ctx, t1); err != nil {
		t.Errorf("t1 should remain: %v", err)
	}
	if err := m.Revoke(ctx, t1); err != nil {
		t.Fatal(err)
	}
	if _, err := m.Validate(ctx, t1); !errors.Is(err, ErrSessionInvalid) {
		t.Errorf("t1 should be revoked: %v", err)
	}
}
