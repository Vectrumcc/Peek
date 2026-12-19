package skills

import (
	"errors"
	"os"
	"path/filepath"
	"regexp"
)

var safeIDRe = regexp.MustCompile(`^[A-Za-z0-9_-]+$`)

// Blobs stores packed skill versions as <Dir>/<skillID>/<hash>.tar.gz.
type Blobs struct{ Dir string }

func (b Blobs) path(skillID, hash string) (string, error) {
	if !safeIDRe.MatchString(skillID) || !safeIDRe.MatchString(hash) {
		return "", errors.New("invalid blob id")
	}
	return filepath.Join(b.Dir, skillID, hash+".tar.gz"), nil
}

// Put writes a blob atomically.
func (b Blobs) Put(skillID, hash string, data []byte) error {
	p, err := b.path(skillID, hash)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(p), ".tmp-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), p)
}

// Get reads a blob; the error satisfies errors.Is(err, os.ErrNotExist) when missing.
func (b Blobs) Get(skillID, hash string) ([]byte, error) {
	p, err := b.path(skillID, hash)
	if err != nil {
		return nil, err
	}
	return os.ReadFile(p)
}

// DeleteSkill removes every blob of a skill.
func (b Blobs) DeleteSkill(skillID string) error {
	if !safeIDRe.MatchString(skillID) {
		return errors.New("invalid blob id")
	}
	return os.RemoveAll(filepath.Join(b.Dir, skillID))
}
