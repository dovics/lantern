package sshclient

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"golang.org/x/crypto/ssh"
)

// Credentials is a resolved credential set used for one SSH connection.
// Password is used for auth_type=password; PrivateKeyPEM + Passphrase for
// auth_type=key.
type Credentials struct {
	AuthType      string
	Password      string
	PrivateKeyPEM string
	Passphrase    string
}

// ErrInvalidPrivateKey is returned when a private key cannot be parsed
// without or with the supplied passphrase.
var ErrInvalidPrivateKey = errors.New("私钥格式无法识别或口令错误")

// keySecret is the plaintext JSON payload encrypted into ssh_connections.secret
// for auth_type=key.
type keySecret struct {
	PEM        string `json:"pem"`
	Passphrase string `json:"passphrase,omitempty"`
}

// ParsePrivateKey parses an OpenSSH/PEM private key, first without a
// passphrase, then with it when non-empty. It returns the signer and the
// normalized key type hint (e.g. "ed25519", "rsa") suitable for secret_hint.
func ParsePrivateKey(pemText, passphrase string) (ssh.Signer, string, error) {
	pemText = normalizePEM(pemText)
	if strings.TrimSpace(pemText) == "" {
		return nil, "", ErrInvalidPrivateKey
	}
	signer, err := ssh.ParsePrivateKey([]byte(pemText))
	if err != nil {
		var missing *ssh.PassphraseMissingError
		if passphrase == "" || !errors.As(err, &missing) {
			// Try with the passphrase anyway: some encrypted formats do not
			// surface PassphraseMissingError.
			if passphrase == "" {
				return nil, "", ErrInvalidPrivateKey
			}
		}
		s2, err2 := ssh.ParsePrivateKeyWithPassphrase([]byte(pemText), []byte(passphrase))
		if err2 != nil {
			return nil, "", ErrInvalidPrivateKey
		}
		signer = s2
	}
	return signer, KeyTypeHint(signer.PublicKey().Type()), nil
}

// normalizePEM trims surrounding whitespace and tolerates keys pasted with
// Windows line endings.
func normalizePEM(s string) string {
	s = strings.ReplaceAll(s, "\r\n", "\n")
	return strings.TrimSpace(s)
}

// KeyTypeHint simplifies ssh key type names for display: "ssh-ed25519" ->
// "ed25519", "ssh-rsa" -> "rsa", "ecdsa-sha2-nistp256" -> "ecdsa".
func KeyTypeHint(keyType string) string {
	switch {
	case keyType == "":
		return ""
	case strings.HasPrefix(keyType, "ssh-"):
		return strings.TrimPrefix(keyType, "ssh-")
	case strings.HasPrefix(keyType, "ecdsa-"):
		return "ecdsa"
	case strings.Contains(keyType, "-"):
		if i := strings.Index(keyType, "-"); i > 0 {
			return keyType[:i]
		}
	}
	return keyType
}

// SecretPlaintext builds the plaintext stored (encrypted) for a connection:
// password -> raw password text; key -> JSON {"pem":...,"passphrase":...}.
func SecretPlaintext(authType, password, privateKeyPEM, passphrase string) ([]byte, string, error) {
	switch authType {
	case "", "password":
		return []byte(password), "password", nil
	case "key":
		_, hint, err := ParsePrivateKey(privateKeyPEM, passphrase)
		if err != nil {
			return nil, "", err
		}
		b, err := json.Marshal(keySecret{PEM: normalizePEM(privateKeyPEM), Passphrase: passphrase})
		if err != nil {
			return nil, "", fmt.Errorf("encode key secret: %w", err)
		}
		return b, hint, nil
	default:
		return nil, "", fmt.Errorf("invalid auth_type %q", authType)
	}
}

// ParseSecret decodes a decrypted secret blob into Credentials.
func ParseSecret(authType string, plaintext []byte) (Credentials, error) {
	switch authType {
	case "", "password":
		return Credentials{AuthType: "password", Password: string(plaintext)}, nil
	case "key":
		var ks keySecret
		if err := json.Unmarshal(plaintext, &ks); err != nil {
			return Credentials{}, errors.New("凭据数据损坏")
		}
		return Credentials{AuthType: "key", PrivateKeyPEM: ks.PEM, Passphrase: ks.Passphrase}, nil
	default:
		return Credentials{}, fmt.Errorf("invalid auth_type %q", authType)
	}
}

// KeyAlgoName returns the public key algorithm name from a key.
func KeyAlgoName(key ssh.PublicKey) string {
	if key == nil {
		return ""
	}
	return key.Type()
}
