package syncer

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/johannSo/ai-head/internal/cli/manifest"
	"github.com/johannSo/ai-head/internal/protocol"
)

// Archive limits, matching the hub's.
const (
	maxSkillBytes = 20 << 20
	maxSkillFiles = 2000
)

var (
	skillNameRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$`)
	hashRe      = regexp.MustCompile(`^[0-9a-f]{64}$`)
)

// validSkillName accepts a single, non-hidden path segment. The directory
// is named after the hub's skill name even when SKILL.md's frontmatter says
// otherwise (git imports with a fallback name).
func validSkillName(n string) bool { return skillNameRe.MatchString(n) && n != ".." }

func checkSkillRef(ref protocol.SkillRef) error {
	if !validSkillName(ref.Name) {
		return fmt.Errorf("invalid skill name %q", ref.Name)
	}
	if !hashRe.MatchString(ref.Hash) {
		return fmt.Errorf("invalid skill hash %q", ref.Hash)
	}
	return nil
}

func cacheRoot(dataDir string) string { return filepath.Join(dataDir, "skills") }

// cached returns the extracted skill dir <data>/skills/<name>/<hash>,
// downloading and verifying the archive if it is not cached yet.
func (r *runner) cached(ref protocol.SkillRef) (string, error) {
	parent := filepath.Join(cacheRoot(r.opts.DataDir), ref.Name)
	dir := filepath.Join(parent, ref.Hash)
	if st, err := os.Stat(dir); err == nil && st.IsDir() {
		return dir, nil
	}
	data, err := r.client.DownloadSkill(r.ctx, ref.URL)
	if err != nil {
		return "", fmt.Errorf("download: %w", err)
	}
	sum := sha256.Sum256(data)
	if got := hex.EncodeToString(sum[:]); got != ref.Hash {
		return "", fmt.Errorf("hash mismatch: archive is %s, expected %s", got[:12], ref.Hash[:12])
	}
	files, err := unpack(data)
	if err != nil {
		return "", fmt.Errorf("unpack: %w", err)
	}
	if err := os.MkdirAll(parent, 0o700); err != nil {
		return "", err
	}
	tmp, err := os.MkdirTemp(parent, "."+ref.Hash[:12]+"-*")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(tmp) // no-op after the rename
	for _, f := range files {
		p := filepath.Join(tmp, filepath.FromSlash(f.name))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			return "", err
		}
		if err := os.WriteFile(p, f.data, f.mode); err != nil {
			return "", err
		}
	}
	if err := os.Chmod(tmp, 0o755); err != nil {
		return "", err
	}
	if err := os.Rename(tmp, dir); err != nil {
		return "", err
	}
	return dir, nil
}

type skillFile struct {
	name string
	data []byte
	mode os.FileMode
}

// unpack reads a skill tar.gz like the hub does: absolute paths and ".."
// are rejected, links skipped, at most 2000 files and 20 MiB of content.
func unpack(tarGz []byte) ([]skillFile, error) {
	gz, err := gzip.NewReader(bytes.NewReader(tarGz))
	if err != nil {
		return nil, err
	}
	defer gz.Close()
	tr := tar.NewReader(gz)
	var out []skillFile
	var total int64
	for {
		h, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, err
		}
		switch h.Typeflag {
		case tar.TypeReg:
		case tar.TypeDir, tar.TypeXGlobalHeader, tar.TypeSymlink, tar.TypeLink:
			continue
		default:
			return nil, fmt.Errorf("unsupported entry %q (type %c)", h.Name, h.Typeflag)
		}
		name, err := cleanPath(h.Name)
		if err != nil {
			return nil, err
		}
		if len(out) >= maxSkillFiles {
			return nil, errors.New("too many files")
		}
		data, err := io.ReadAll(io.LimitReader(tr, maxSkillBytes-total+1))
		if err != nil {
			return nil, err
		}
		if total += int64(len(data)); total > maxSkillBytes {
			return nil, errors.New("skill too large")
		}
		mode := os.FileMode(0o644)
		if fs.FileMode(h.Mode)&0o111 != 0 {
			mode = 0o755
		}
		out = append(out, skillFile{name: name, data: data, mode: mode})
	}
	return out, nil
}

func cleanPath(p string) (string, error) {
	p = strings.ReplaceAll(p, "\\", "/")
	if p == "" || strings.HasPrefix(p, "/") {
		return "", fmt.Errorf("invalid path %q", p)
	}
	for _, seg := range strings.Split(p, "/") {
		if seg == ".." {
			return "", fmt.Errorf("invalid path %q", p)
		}
	}
	c := path.Clean(p)
	if c == "." {
		return "", fmt.Errorf("invalid path %q", p)
	}
	return c, nil
}

// installDir copies src to <skillsDir>/<name> through a temp dir and a
// rename, replacing an existing (managed) copy.
func installDir(src, skillsDir, name string) error {
	if err := os.MkdirAll(skillsDir, 0o755); err != nil {
		return err
	}
	target := filepath.Join(skillsDir, name)
	tmp := filepath.Join(skillsDir, "."+name+".aihead-tmp")
	old := filepath.Join(skillsDir, "."+name+".aihead-old")
	if err := os.RemoveAll(tmp); err != nil {
		return err
	}
	if err := os.RemoveAll(old); err != nil {
		return err
	}
	if err := copyTree(src, tmp); err != nil {
		os.RemoveAll(tmp)
		return err
	}
	replacing := exists(target)
	if replacing {
		if err := os.Rename(target, old); err != nil {
			os.RemoveAll(tmp)
			return err
		}
	}
	if err := os.Rename(tmp, target); err != nil {
		if replacing {
			_ = os.Rename(old, target)
		}
		os.RemoveAll(tmp)
		return err
	}
	return os.RemoveAll(old)
}

// copyTree copies regular files and directories from src into a new dst.
func copyTree(src, dst string) error {
	return filepath.WalkDir(src, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(src, p)
		if err != nil {
			return err
		}
		to := filepath.Join(dst, rel)
		switch {
		case d.IsDir():
			return os.MkdirAll(to, 0o755)
		case d.Type().IsRegular():
			info, err := d.Info()
			if err != nil {
				return err
			}
			data, err := os.ReadFile(p)
			if err != nil {
				return err
			}
			return os.WriteFile(to, data, info.Mode().Perm())
		}
		return nil // the cache holds no links; ignore anything odd
	})
}

// intact is the cheap per-run check that an installed copy is still there.
func intact(dir string) bool {
	st, err := os.Lstat(dir)
	if err != nil || !st.IsDir() {
		return false
	}
	st, err = os.Stat(filepath.Join(dir, "SKILL.md"))
	return err == nil && st.Mode().IsRegular()
}

// gcCache drops cached skill versions the manifest no longer references.
func gcCache(dataDir string, m *manifest.Manifest) {
	keep := map[string]bool{}
	for _, skills := range m.Skills {
		for name, hash := range skills {
			keep[name+"/"+hash] = true
		}
	}
	root := cacheRoot(dataDir)
	names, _ := os.ReadDir(root)
	for _, n := range names {
		dir := filepath.Join(root, n.Name())
		versions, _ := os.ReadDir(dir)
		left := 0
		for _, v := range versions {
			if keep[n.Name()+"/"+v.Name()] {
				left++
				continue
			}
			_ = os.RemoveAll(filepath.Join(dir, v.Name()))
		}
		if left == 0 {
			_ = os.RemoveAll(dir)
		}
	}
}
