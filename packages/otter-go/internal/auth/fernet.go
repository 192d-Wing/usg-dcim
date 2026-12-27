// Fernet encryption for secrets stored in the database: IdP refresh
// tokens and DNSSEC private keys. Same key (DCIM_DNS_DNSSEC_SECRET) and
// stored form the Python side used, so rows it wrote stay readable.
//
// Python's cryptography.fernet uses urlsafe-base64-encoded 32-byte
// keys; github.com/fernet/fernet-go matches that format byte for byte
// so DCIM_DNS_DNSSEC_SECRET drops in without translation.
//
// Storage format:
//   "enc:v1:" + fernet_token
// The prefix lets us distinguish encrypted from legacy plaintext rows
// (`otter-go-migrate -cmd encrypt-dnssec-keys` converts DNSSEC keys).
package auth

import (
	"errors"
	"strings"
	"time"

	"github.com/fernet/fernet-go"
)

const encPrefix = "enc:v1:"

// FernetConfig holds the key set Fernet uses. Empty Keys means
// encryption is disabled — storage falls back to plaintext (with a
// warning logged at startup).
type FernetConfig struct {
	Keys []*fernet.Key
}

// ParseFernetKey decodes a single urlsafe-base64 32-byte key, matching
// the Python `Fernet(secret.encode("ascii"))` shape. Multiple keys can
// be passed comma-separated to support key rotation: encryption uses
// the first key, decryption tries all in order.
func ParseFernetKey(csv string) (FernetConfig, error) {
	csv = strings.TrimSpace(csv)
	if csv == "" {
		return FernetConfig{}, nil
	}
	parts := strings.Split(csv, ",")
	cleaned := make([]string, 0, len(parts))
	for _, p := range parts {
		if p = strings.TrimSpace(p); p != "" {
			cleaned = append(cleaned, p)
		}
	}
	if len(cleaned) == 0 {
		return FernetConfig{}, errors.New("fernet: no keys parsed")
	}
	keys, err := fernet.DecodeKeys(cleaned...)
	if err != nil {
		return FernetConfig{}, err
	}
	return FernetConfig{Keys: keys}, nil
}

// Encrypt returns the "enc:v1:<fernet>" stored form. When
// no keys are configured returns the plaintext untouched — caller
// chooses whether to warn or refuse.
func (cfg FernetConfig) Encrypt(plain string) (string, error) {
	if len(cfg.Keys) == 0 {
		return plain, nil
	}
	box, err := fernet.EncryptAndSign([]byte(plain), cfg.Keys[0])
	if err != nil {
		return "", err
	}
	return encPrefix + string(box), nil
}

// Decrypt handles both the "enc:v1:" envelope and legacy
// plaintext rows. ttl=0 disables the freshness check.
func (cfg FernetConfig) Decrypt(stored string) (string, error) {
	if !strings.HasPrefix(stored, encPrefix) {
		return stored, nil
	}
	if len(cfg.Keys) == 0 {
		return "", errors.New("value is encrypted but DCIM_DNS_DNSSEC_SECRET is not set")
	}
	box := stored[len(encPrefix):]
	if msg := fernet.VerifyAndDecrypt([]byte(box), time.Duration(0), cfg.Keys); msg != nil {
		return string(msg), nil
	}
	return "", errors.New("fernet: decrypt failed (key mismatch or ciphertext tampered)")
}

// Current reports whether stored is already encrypted under the first
// key, the one Encrypt uses.
func (cfg FernetConfig) Current(stored string) bool {
	if len(cfg.Keys) == 0 || !strings.HasPrefix(stored, encPrefix) {
		return false
	}
	_, err := FernetConfig{Keys: cfg.Keys[:1]}.Decrypt(stored)
	return err == nil
}
