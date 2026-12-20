// Package skillpack builds and reads the deterministic tar.gz archives the
// hub stores and serves for Agent Skills. It is shared by the server and the
// CLI, so the archive safety rules live in one place. Standard library only.
package skillpack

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
	"path"
	"sort"
	"strings"
)

// Archive limits.
const (
	MaxTotalBytes = 20 << 20
	MaxFiles      = 2000
)

// File is one file of a skill. Only Mode's executable bit is meaningful:
// Pack writes 0755 when any executable bit is set, else 0644, and Unpack
// returns the archive's permission bits unchanged (use Executable).
type File struct {
	Data []byte
	Mode fs.FileMode
}

// Executable reports whether any executable bit is set.
func (f File) Executable() bool { return f.Mode&0o111 != 0 }

// Pack builds a deterministic tar.gz (sorted paths, zero mtime/uid/gid, mode
// 0644 or 0755). hash is the hex sha256 of the archive.
func Pack(files map[string]File) (tarGz []byte, hash string, err error) {
	names := make([]string, 0, len(files))
	for n := range files {
		names = append(names, n)
	}
	sort.Strings(names)
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf) // zero header ModTime, no name
	tw := tar.NewWriter(gz)
	for _, n := range names {
		f := files[n]
		mode := int64(0o644)
		if f.Executable() {
			mode = 0o755
		}
		if err := tw.WriteHeader(&tar.Header{Typeflag: tar.TypeReg, Name: n, Mode: mode, Size: int64(len(f.Data)), Format: tar.FormatPAX}); err != nil {
			return nil, "", err
		}
		if _, err := tw.Write(f.Data); err != nil {
			return nil, "", err
		}
	}
	if err := tw.Close(); err != nil {
		return nil, "", err
	}
	if err := gz.Close(); err != nil {
		return nil, "", err
	}
	sum := sha256.Sum256(buf.Bytes())
	return buf.Bytes(), hex.EncodeToString(sum[:]), nil
}

// CleanPath validates and normalises an archive member path: relative,
// slash-separated, no "..".
func CleanPath(p string) (string, error) {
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
	if c == "." || c == "" {
		return "", fmt.Errorf("invalid path %q", p)
	}
	return c, nil
}

// Limiter enforces MaxFiles and MaxTotalBytes across the files of one skill.
type Limiter struct {
	files int
	total int64
}

// Add accounts for one more file of n bytes.
func (l *Limiter) Add(n int64) error {
	l.files++
	l.total += n
	if l.files > MaxFiles {
		return errors.New("too many files")
	}
	if l.total > MaxTotalBytes {
		return errors.New("skill too large")
	}
	return nil
}

// ReadLimited reads one file from r without exceeding the remaining budget.
func (l *Limiter) ReadLimited(r io.Reader) ([]byte, error) {
	b, err := io.ReadAll(io.LimitReader(r, MaxTotalBytes-l.total+1))
	if err != nil {
		return nil, err
	}
	return b, l.Add(int64(len(b)))
}

// Unpack reads a tar.gz, rejecting absolute paths and "..", skipping links,
// more than MaxFiles files or more than MaxTotalBytes of content.
func Unpack(tarGz []byte) (map[string]File, error) {
	gz, err := gzip.NewReader(bytes.NewReader(tarGz))
	if err != nil {
		return nil, err
	}
	defer gz.Close()
	tr := tar.NewReader(gz)
	out := map[string]File{}
	var l Limiter
	for {
		h, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, err
		}
		switch h.Typeflag {
		case tar.TypeDir:
			continue
		case tar.TypeReg:
		case tar.TypeXGlobalHeader, tar.TypeSymlink, tar.TypeLink:
			continue // links are skipped, not fatal
		default:
			return nil, fmt.Errorf("unsupported entry %q (type %c)", h.Name, h.Typeflag)
		}
		name, err := CleanPath(h.Name)
		if err != nil {
			return nil, err
		}
		data, err := l.ReadLimited(tr)
		if err != nil {
			return nil, err
		}
		out[name] = File{Data: data, Mode: fs.FileMode(h.Mode) & 0o777}
	}
	return out, nil
}
