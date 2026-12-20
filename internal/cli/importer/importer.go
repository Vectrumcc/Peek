// Package importer collects the skills and MCP entries on this machine that
// aihead does not manage, for upload to the hub.
package importer

import (
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"github.com/johannSo/ai-head/internal/cli/harness"
	"github.com/johannSo/ai-head/internal/cli/manifest"
	"github.com/johannSo/ai-head/internal/protocol"
	"github.com/johannSo/ai-head/internal/skillpack"
)

var skillNameRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$`)

// Result is what Collect found.
type Result struct {
	Request protocol.ImportRequest
	// Notes explain what was skipped or deduplicated.
	Notes []string
}

// Empty reports whether there is nothing to import.
func (r Result) Empty() bool { return len(r.Request.Skills) == 0 && len(r.Request.MCPs) == 0 }

// Collect scans the adapters' skills dirs and MCP configs. Skills and MCP
// entries listed in m, hidden directories, the `aihead` gateway entry
// (`aihead` and `aihead-*`) and skills over the archive limit are left out.
// Skills with the same name in several harnesses are sent once (the first
// adapter wins). only restricts the scan to one harness; "" means all
// detected ones.
func Collect(adapters []harness.Adapter, m *manifest.Manifest, only protocol.Harness) (Result, error) {
	var res Result
	seen := map[string]protocol.Harness{}
	matched := false
	for _, a := range adapters {
		h := a.ID()
		if only != "" {
			if h != only {
				continue
			}
		} else if !a.Detect() {
			continue
		}
		matched = true
		collectSkills(a, m, seen, &res)
		collectMCP(a, m, &res)
	}
	if only != "" && !matched {
		return res, fmt.Errorf("unknown harness %q", only)
	}
	return res, nil
}

func collectSkills(a harness.Adapter, m *manifest.Manifest, seen map[string]protocol.Harness, res *Result) {
	h := a.ID()
	dir := a.SkillsDir()
	entries, err := os.ReadDir(dir)
	if err != nil {
		if !os.IsNotExist(err) {
			res.Notes = append(res.Notes, fmt.Sprintf("%s: cannot read %s: %v", h, dir, err))
		}
		return
	}
	for _, e := range entries {
		name := e.Name()
		if strings.HasPrefix(name, ".") {
			continue
		}
		path := filepath.Join(dir, name)
		if st, err := os.Stat(path); err != nil || !st.IsDir() { // follows a symlinked dir
			continue
		}
		if st, err := os.Stat(filepath.Join(path, "SKILL.md")); err != nil || !st.Mode().IsRegular() {
			continue
		}
		if _, managed := m.Skills[h][name]; managed {
			continue
		}
		if !skillNameRe.MatchString(name) {
			res.Notes = append(res.Notes, fmt.Sprintf("%s: skipped skill %q: invalid name", h, name))
			continue
		}
		if first, dup := seen[name]; dup {
			res.Notes = append(res.Notes, fmt.Sprintf("%s: skill %q already taken from %s", h, name, first))
			continue
		}
		tgz, err := packDir(path)
		if err != nil {
			res.Notes = append(res.Notes, fmt.Sprintf("%s: skipped skill %q: %v", h, name, err))
			continue
		}
		seen[name] = h
		res.Request.Skills = append(res.Request.Skills, protocol.ImportSkill{Name: name, TarGz: tgz})
	}
}

// packDir archives a skill directory, enforcing the shared size limits.
// Regular files and symlinks that resolve to regular files are included;
// symlinked directories and special files are skipped.
func packDir(root string) ([]byte, error) {
	// The skills dir entry may itself be a symlink (WalkDir would not enter it).
	resolved, err := filepath.EvalSymlinks(root)
	if err != nil {
		return nil, err
	}
	root = resolved
	files := map[string]skillpack.File{}
	var total int64
	err = filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			return nil
		}
		// Follow symlinked files only when the target is a regular file;
		// symlinked directories are never followed (no loops).
		info, err := os.Stat(p)
		if err != nil || !info.Mode().IsRegular() {
			return nil
		}
		if total += info.Size(); total > skillpack.MaxTotalBytes {
			return fmt.Errorf("larger than %d MiB", skillpack.MaxTotalBytes>>20)
		}
		if len(files) >= skillpack.MaxFiles {
			return fmt.Errorf("more than %d files", skillpack.MaxFiles)
		}
		data, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(root, p)
		if err != nil {
			return err
		}
		files[filepath.ToSlash(rel)] = skillpack.File{Data: data, Mode: info.Mode()}
		return nil
	})
	if err != nil {
		return nil, err
	}
	if _, ok := files["SKILL.md"]; !ok {
		return nil, fmt.Errorf("SKILL.md missing after resolving links")
	}
	tgz, _, err := skillpack.Pack(files)
	return tgz, err
}

func collectMCP(a harness.Adapter, m *manifest.Manifest, res *Result) {
	h := a.ID()
	entries, err := a.ListMCP()
	if err != nil {
		res.Notes = append(res.Notes, fmt.Sprintf("%s: cannot read MCP config: %v", h, err))
		return
	}
	owned := map[string]bool{}
	for _, n := range m.MCP[h] {
		owned[n] = true
	}
	names := make([]string, 0, len(entries))
	for n := range entries {
		if owned[n] || n == "aihead" || strings.HasPrefix(n, "aihead-") {
			continue
		}
		names = append(names, n)
	}
	sort.Strings(names)
	for _, n := range names {
		e := entries[n]
		e.Name = n
		res.Request.MCPs = append(res.Request.MCPs, protocol.ImportMCP{Harness: h, Entry: e})
	}
}
