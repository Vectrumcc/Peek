// Package manifest records what the CLI installed on this machine, so later
// syncs only ever change or remove their own items.
package manifest

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"

	"github.com/johannSo/Peek/internal/protocol"
)

// FileName is the manifest's name inside the data dir.
const FileName = "manifest.json"

// Manifest is the set of items peek manages per harness.
type Manifest struct {
	// Revision is the desired-state revision of the last applied sync.
	Revision string `json:"revision"`
	// LastSync is the RFC 3339 time of the last completed sync.
	LastSync string `json:"lastSync,omitempty"`
	// Skills maps harness → skill name → installed archive hash.
	Skills map[protocol.Harness]map[string]string `json:"skills"`
	// MCP lists the MCP entry names we wrote, per harness.
	MCP map[protocol.Harness][]string `json:"mcp"`
	// AIProxy is true where we set the AI-proxy settings.
	AIProxy map[protocol.Harness]bool `json:"aiProxy"`
	// Adopted lists the managed items ("skill/<name>", "mcp/<name>") that
	// were on this machine before peek took them over. Logging out leaves
	// them in place.
	Adopted map[protocol.Harness][]string `json:"adopted,omitempty"`
	// BackedUp lists config files already copied to <file>.peek.bak.
	BackedUp []string `json:"backedUp"`
}

// Path is the manifest location inside dataDir.
func Path(dataDir string) string { return filepath.Join(dataDir, FileName) }

// New returns an empty manifest with all maps allocated.
func New() *Manifest {
	m := &Manifest{}
	m.init()
	return m
}

func (m *Manifest) init() {
	if m.Skills == nil {
		m.Skills = map[protocol.Harness]map[string]string{}
	}
	if m.MCP == nil {
		m.MCP = map[protocol.Harness][]string{}
	}
	if m.AIProxy == nil {
		m.AIProxy = map[protocol.Harness]bool{}
	}
	if m.Adopted == nil {
		m.Adopted = map[protocol.Harness][]string{}
	}
}

// IsAdopted reports whether the user had the item before peek managed it.
func (m *Manifest) IsAdopted(h protocol.Harness, kind, name string) bool {
	return slices.Contains(m.Adopted[h], kind+"/"+name)
}

// SetAdopted records or clears an adopted item.
func (m *Manifest) SetAdopted(h protocol.Harness, kind, name string, on bool) {
	key := kind + "/" + name
	m.Adopted[h] = slices.DeleteFunc(m.Adopted[h], func(s string) bool { return s == key })
	if on {
		m.Adopted[h] = append(m.Adopted[h], key)
	}
}

// Load reads the manifest from dataDir. A missing file yields an empty
// manifest.
func Load(dataDir string) (*Manifest, error) {
	b, err := os.ReadFile(Path(dataDir))
	if errors.Is(err, os.ErrNotExist) {
		return New(), nil
	}
	if err != nil {
		return nil, err
	}
	m := &Manifest{}
	if err := json.Unmarshal(b, m); err != nil {
		return nil, fmt.Errorf("parse %s: %w", Path(dataDir), err)
	}
	m.init()
	return m, nil
}

// Save writes the manifest atomically with mode 0600.
func (m *Manifest) Save(dataDir string) error {
	if err := os.MkdirAll(dataDir, 0o700); err != nil {
		return err
	}
	m.prune()
	b, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dataDir, ".manifest-*.tmp")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if err := tmp.Chmod(0o600); err != nil {
		tmp.Close()
		return err
	}
	if _, err := tmp.Write(append(b, '\n')); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), Path(dataDir))
}

// prune drops empty per-harness entries so the file stays readable.
func (m *Manifest) prune() {
	m.init()
	for h, s := range m.Skills {
		if len(s) == 0 {
			delete(m.Skills, h)
		}
	}
	for h, n := range m.MCP {
		if len(n) == 0 {
			delete(m.MCP, h)
		}
	}
	for h, n := range m.Adopted {
		if len(n) == 0 {
			delete(m.Adopted, h)
		}
	}
	for h, on := range m.AIProxy {
		if !on {
			delete(m.AIProxy, h)
		}
	}
}

// Remove deletes the manifest; a missing file is not an error.
func Remove(dataDir string) error {
	if err := os.Remove(Path(dataDir)); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}

// Empty reports whether the manifest manages nothing.
func (m *Manifest) Empty() bool {
	m.prune()
	return len(m.Skills) == 0 && len(m.MCP) == 0 && len(m.AIProxy) == 0
}
