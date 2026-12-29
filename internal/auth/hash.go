// Package auth implements LANtern's site login primitives: Argon2id password
// hashing, KEK derivation from the admin password, the in-memory AES-256-GCM
// credential vault, session token helpers and the login rate limiter.
//
// See docs/superpowers/specs/2026-12-29-ssh-client-design.md §2.
package auth

import (
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"golang.org/x/crypto/argon2"
)

// Argon2id parameters for both password hashing and KEK derivation
// (m=64 MiB, t=3, p=2).
const (
	argonTime    = 3
	argonMemory  = 64 * 1024 // KiB (64 MiB)
	argonThreads = 2
	argonKeyLen  = 32
	SaltLen      = 16
)

// ErrInvalidHash is returned when a stored password hash cannot be parsed.
var ErrInvalidHash = errors.New("auth: invalid password hash")

// GenerateSalt returns a fresh 16-byte random salt.
func GenerateSalt() ([]byte, error) {
	salt := make([]byte, SaltLen)
	if _, err := rand.Read(salt); err != nil {
		return nil, fmt.Errorf("auth: generate salt: %w", err)
	}
	return salt, nil
}

// HashPassword hashes password with Argon2id using a fresh random salt and
// returns the PHC-style encoding:
// $argon2id$v=19$m=65536,t=3,p=2$<salt>$<hash>.
func HashPassword(password string) (string, error) {
	salt, err := GenerateSalt()
	if err != nil {
		return "", err
	}
	return HashPasswordWithSalt(password, salt), nil
}

// HashPasswordWithSalt hashes password with the given salt.
func HashPasswordWithSalt(password string, salt []byte) string {
	key := argon2.IDKey([]byte(password), salt, argonTime, argonMemory, argonThreads, argonKeyLen)
	b64 := base64.RawStdEncoding
	return fmt.Sprintf("$argon2id$v=%d$m=%d,t=%d,p=%d$%s$%s",
		argon2.Version, argonMemory, argonTime, argonThreads,
		b64.EncodeToString(salt), b64.EncodeToString(key))
}

// VerifyPassword checks password against an encoded Argon2id hash. It parses
// the parameters from the encoded string so old hashes keep working if the
// defaults ever change.
func VerifyPassword(encoded, password string) (bool, error) {
	params, salt, want, err := parseHash(encoded)
	if err != nil {
		return false, err
	}
	got := argon2.IDKey([]byte(password), salt, params.time, params.memory, params.threads, uint32(len(want)))
	return subtle.ConstantTimeCompare(got, want) == 1, nil
}

type argonParams struct {
	memory  uint32
	time    uint32
	threads uint8
}

func parseHash(encoded string) (argonParams, []byte, []byte, error) {
	parts := strings.Split(encoded, "$")
	// ["", "argon2id", "v=19", "m=65536,t=3,p=2", salt, hash]
	if len(parts) != 6 || parts[0] != "" || parts[1] != "argon2id" {
		return argonParams{}, nil, nil, ErrInvalidHash
	}
	var version int
	if _, err := fmt.Sscanf(parts[2], "v=%d", &version); err != nil || version != argon2.Version {
		return argonParams{}, nil, nil, ErrInvalidHash
	}
	var p argonParams
	var mem, t, par int
	if _, err := fmt.Sscanf(parts[3], "m=%d,t=%d,p=%d", &mem, &t, &par); err != nil ||
		mem <= 0 || t <= 0 || par <= 0 || par > 255 {
		return argonParams{}, nil, nil, ErrInvalidHash
	}
	// Reject absurd parameters that could exhaust memory.
	if mem > 1<<20 || t > 16 {
		return argonParams{}, nil, nil, ErrInvalidHash
	}
	p = argonParams{memory: uint32(mem), time: uint32(t), threads: uint8(par)}
	b64 := base64.RawStdEncoding
	salt, err := b64.DecodeString(parts[4])
	if err != nil || len(salt) == 0 {
		return argonParams{}, nil, nil, ErrInvalidHash
	}
	hash, err := b64.DecodeString(parts[5])
	if err != nil || len(hash) < 16 {
		return argonParams{}, nil, nil, ErrInvalidHash
	}
	return p, salt, hash, nil
}

// DeriveKEK derives the 32-byte credential encryption key from the admin
// password and the stored 16-byte kdf_salt (Argon2id, same parameters as
// password hashing).
func DeriveKEK(password string, salt []byte) []byte {
	return argon2.IDKey([]byte(password), salt, argonTime, argonMemory, argonThreads, argonKeyLen)
}

// HashParamsString exposes the canonical parameter prefix for tests/docs.
func HashParamsString() string {
	return "m=" + strconv.Itoa(argonMemory) + ",t=" + strconv.Itoa(argonTime) + ",p=" + strconv.Itoa(argonThreads)
}
