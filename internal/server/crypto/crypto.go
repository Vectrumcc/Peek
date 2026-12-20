// Package crypto provides AES-256-GCM sealing and token helpers.
package crypto

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// LoadOrCreateKey returns the 32-byte secret key. envHex (64 hex chars) wins if
// set; otherwise the key is read from or generated into dataDir/secret.key (0600).
func LoadOrCreateKey(dataDir, envHex string) ([]byte, error) {
	if envHex != "" {
		k, err := hex.DecodeString(strings.TrimSpace(envHex))
		if err != nil || len(k) != 32 {
			return nil, errors.New("AIHEAD_SECRET_KEY must be 64 hex characters")
		}
		return k, nil
	}
	path := filepath.Join(dataDir, "secret.key")
	if k, err := readKeyFile(path); err == nil || !errors.Is(err, os.ErrNotExist) {
		return k, err
	}
	k := make([]byte, 32)
	if _, err := rand.Read(k); err != nil {
		return nil, err
	}
	if err := os.MkdirAll(dataDir, 0o700); err != nil {
		return nil, err
	}
	// Write a private temp file, then hard-link it into place: link fails if
	// secret.key already exists, so concurrent starts end up with one key and
	// no reader ever sees a partially written file.
	tmp, err := os.CreateTemp(dataDir, ".secret.key.*")
	if err != nil {
		return nil, err
	}
	defer os.Remove(tmp.Name())
	if err := tmp.Chmod(0o600); err != nil {
		tmp.Close()
		return nil, err
	}
	if _, err := tmp.WriteString(hex.EncodeToString(k) + "\n"); err != nil {
		tmp.Close()
		return nil, err
	}
	if err := tmp.Close(); err != nil {
		return nil, err
	}
	if err := os.Link(tmp.Name(), path); err != nil {
		if errors.Is(err, os.ErrExist) {
			return readKeyFile(path) // another start won the race
		}
		return nil, err
	}
	return k, nil
}

func readKeyFile(path string) ([]byte, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	k, err := hex.DecodeString(strings.TrimSpace(string(b)))
	if err != nil || len(k) != 32 {
		return nil, fmt.Errorf("%s: invalid key file", path)
	}
	return k, nil
}

// Box seals and opens secrets with AES-256-GCM.
type Box struct{ Key []byte }

func (b Box) gcm() (cipher.AEAD, error) {
	blk, err := aes.NewCipher(b.Key)
	if err != nil {
		return nil, err
	}
	return cipher.NewGCM(blk)
}

// Seal returns base64(nonce || ciphertext).
func (b Box) Seal(plain []byte) (string, error) {
	g, err := b.gcm()
	if err != nil {
		return "", err
	}
	nonce := make([]byte, g.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return "", err
	}
	return base64.StdEncoding.EncodeToString(g.Seal(nonce, nonce, plain, nil)), nil
}

func (b Box) Open(s string) ([]byte, error) {
	raw, err := base64.StdEncoding.DecodeString(s)
	if err != nil {
		return nil, err
	}
	g, err := b.gcm()
	if err != nil {
		return nil, err
	}
	if len(raw) < g.NonceSize() {
		return nil, errors.New("ciphertext too short")
	}
	return g.Open(nil, raw[:g.NonceSize()], raw[g.NonceSize():], nil)
}

func (b Box) SealJSON(v any) (string, error) {
	j, err := json.Marshal(v)
	if err != nil {
		return "", err
	}
	return b.Seal(j)
}

func (b Box) OpenJSON(s string, v any) error {
	j, err := b.Open(s)
	if err != nil {
		return err
	}
	return json.Unmarshal(j, v)
}

// NewToken returns prefix + 32 random bytes, base64url (no padding).
func NewToken(prefix string) string {
	r := make([]byte, 32)
	if _, err := rand.Read(r); err != nil {
		panic(err)
	}
	return prefix + base64.RawURLEncoding.EncodeToString(r)
}

// HashToken returns the hex SHA-256 of tok.
func HashToken(tok string) string {
	h := sha256.Sum256([]byte(tok))
	return hex.EncodeToString(h[:])
}
