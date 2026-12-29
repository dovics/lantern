package auth

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"errors"
	"fmt"
	"sync"
)

// ErrVaultLocked is returned when the credential vault has no KEK loaded
// (after a restart or once every session has logged out).
var ErrVaultLocked = errors.New("auth: vault locked")

// ErrVaultUnconfigured is returned by Encrypt when no key is set.
var ErrVaultUnconfigured = ErrVaultLocked

// Vault holds the in-memory KEK and encrypts/decrypts SSH credentials with
// AES-256-GCM. Ciphertext layout: nonce(12) || ciphertext || tag(16). It is
// safe for concurrent use.
type Vault struct {
	mu  sync.RWMutex
	kek []byte
}

// NewVault returns a locked vault.
func NewVault() *Vault { return &Vault{} }

// SetKEK installs a copy of kek (expected 32 bytes for AES-256).
func (v *Vault) SetKEK(kek []byte) error {
	if len(kek) != 32 {
		return fmt.Errorf("auth: KEK must be 32 bytes, got %d", len(kek))
	}
	cp := make([]byte, 32)
	copy(cp, kek)
	v.mu.Lock()
	if v.kek != nil {
		zero(v.kek)
	}
	v.kek = cp
	v.mu.Unlock()
	return nil
}

// Clear wipes the KEK and locks the vault.
func (v *Vault) Clear() {
	v.mu.Lock()
	if v.kek != nil {
		zero(v.kek)
		v.kek = nil
	}
	v.mu.Unlock()
}

// Locked reports whether no KEK is loaded.
func (v *Vault) Locked() bool {
	v.mu.RLock()
	defer v.mu.RUnlock()
	return v.kek == nil
}

// Encrypt encrypts plaintext with AES-256-GCM and returns nonce||ct||tag.
func (v *Vault) Encrypt(plaintext []byte) ([]byte, error) {
	v.mu.RLock()
	defer v.mu.RUnlock()
	if v.kek == nil {
		return nil, ErrVaultLocked
	}
	block, err := aes.NewCipher(v.kek)
	if err != nil {
		return nil, fmt.Errorf("auth: aes cipher: %w", err)
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return nil, fmt.Errorf("auth: gcm: %w", err)
	}
	nonce := make([]byte, gcm.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return nil, fmt.Errorf("auth: nonce: %w", err)
	}
	out := make([]byte, len(nonce), len(nonce)+len(plaintext)+gcm.Overhead())
	copy(out, nonce)
	return gcm.Seal(out, nonce, plaintext, nil), nil
}

// Decrypt reverses Encrypt.
func (v *Vault) Decrypt(blob []byte) ([]byte, error) {
	v.mu.RLock()
	defer v.mu.RUnlock()
	if v.kek == nil {
		return nil, ErrVaultLocked
	}
	block, err := aes.NewCipher(v.kek)
	if err != nil {
		return nil, fmt.Errorf("auth: aes cipher: %w", err)
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return nil, fmt.Errorf("auth: gcm: %w", err)
	}
	if len(blob) < gcm.NonceSize()+gcm.Overhead() {
		return nil, errors.New("auth: ciphertext too short")
	}
	nonce := blob[:gcm.NonceSize()]
	ct := blob[gcm.NonceSize():]
	pt, err := gcm.Open(nil, nonce, ct, nil)
	if err != nil {
		return nil, errors.New("auth: decrypt failed")
	}
	return pt, nil
}

func zero(b []byte) {
	for i := range b {
		b[i] = 0
	}
}

// EncryptWithKEK encrypts plaintext with an explicit 32-byte KEK
// (nonce||ciphertext||tag). Used when re-encrypting credentials during a
// password change before the vault holds the new key.
func EncryptWithKEK(kek, plaintext []byte) ([]byte, error) {
	if len(kek) != 32 {
		return nil, errors.New("auth: KEK must be 32 bytes")
	}
	block, err := aes.NewCipher(kek)
	if err != nil {
		return nil, fmt.Errorf("auth: aes cipher: %w", err)
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return nil, fmt.Errorf("auth: gcm: %w", err)
	}
	nonce := make([]byte, gcm.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return nil, fmt.Errorf("auth: nonce: %w", err)
	}
	out := make([]byte, len(nonce), len(nonce)+len(plaintext)+gcm.Overhead())
	copy(out, nonce)
	return gcm.Seal(out, nonce, plaintext, nil), nil
}

// DecryptWithKEK reverses EncryptWithKEK.
func DecryptWithKEK(kek, blob []byte) ([]byte, error) {
	if len(kek) != 32 {
		return nil, errors.New("auth: KEK must be 32 bytes")
	}
	block, err := aes.NewCipher(kek)
	if err != nil {
		return nil, fmt.Errorf("auth: aes cipher: %w", err)
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return nil, fmt.Errorf("auth: gcm: %w", err)
	}
	if len(blob) < gcm.NonceSize()+gcm.Overhead() {
		return nil, errors.New("auth: ciphertext too short")
	}
	pt, err := gcm.Open(nil, blob[:gcm.NonceSize()], blob[gcm.NonceSize():], nil)
	if err != nil {
		return nil, errors.New("auth: decrypt failed")
	}
	return pt, nil
}
