// Package skills packages, stores and serves Agent Skills (directories with a
// SKILL.md) and exposes the upload / inline-edit API.
package skills

import (
	"archive/tar"
	"archive/zip"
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

const (
	MaxTotalBytes = 20 << 20
	MaxFiles      = 2000
)

// File is one file of a skill; Mode carries only the executable bit
// (normalised to 0644 / 0755 by Pack).
type File struct {
	Data []byte
	Mode fs.FileMode
}

func (f File) executable() bool { return f.Mode&0o111 != 0 }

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
		if f.executable() {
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

// cleanPath validates and normalises an archive member path.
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
	if c == "." || c == "" {
		return "", fmt.Errorf("invalid path %q", p)
	}
	return c, nil
}

type limiter struct {
	files int
	total int64
}

func (l *limiter) add(n int64) error {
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

func readLimited(r io.Reader, l *limiter) ([]byte, error) {
	b, err := io.ReadAll(io.LimitReader(r, MaxTotalBytes-l.total+1))
	if err != nil {
		return nil, err
	}
	return b, l.add(int64(len(b)))
}

// Unpack reads a tar.gz, rejecting absolute paths and "..", skipping links, more than
// 2000 files or more than 20 MiB of content.
func Unpack(tarGz []byte) (map[string]File, error) {
	gz, err := gzip.NewReader(bytes.NewReader(tarGz))
	if err != nil {
		return nil, err
	}
	defer gz.Close()
	tr := tar.NewReader(gz)
	out := map[string]File{}
	var l limiter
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
		name, err := cleanPath(h.Name)
		if err != nil {
			return nil, err
		}
		data, err := readLimited(tr, &l)
		if err != nil {
			return nil, err
		}
		out[name] = File{Data: data, Mode: fs.FileMode(h.Mode) & 0o777}
	}
	return out, nil
}

// unzip reads a zip archive with the same restrictions as Unpack.
func unzip(data []byte) (map[string]File, error) {
	zr, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		return nil, err
	}
	if len(zr.File) > MaxFiles*2 {
		return nil, errors.New("too many files")
	}
	out := map[string]File{}
	var l limiter
	for _, zf := range zr.File {
		if zf.FileInfo().IsDir() {
			continue
		}
		if zf.Mode()&fs.ModeSymlink != 0 {
			continue
		}
		if strings.HasPrefix(zf.Name, "__MACOSX/") {
			continue
		}
		name, err := cleanPath(zf.Name)
		if err != nil {
			return nil, err
		}
		rc, err := zf.Open()
		if err != nil {
			return nil, err
		}
		b, err := readLimited(rc, &l)
		rc.Close()
		if err != nil {
			return nil, err
		}
		out[name] = File{Data: b, Mode: zf.Mode() & 0o777}
	}
	return out, nil
}

// ReadArchive unpacks an uploaded zip or tar.gz (detected by magic bytes) and
// strips a single top-level folder.
func ReadArchive(data []byte) (map[string]File, error) {
	var files map[string]File
	var err error
	switch {
	case bytes.HasPrefix(data, []byte("PK\x03\x04")):
		files, err = unzip(data)
	case bytes.HasPrefix(data, []byte{0x1f, 0x8b}):
		files, err = Unpack(data)
	default:
		return nil, errors.New("unsupported archive: expected zip or tar.gz")
	}
	if err != nil {
		return nil, err
	}
	return stripTopFolder(files), nil
}

func stripTopFolder(files map[string]File) map[string]File {
	top := ""
	for n := range files {
		i := strings.IndexByte(n, '/')
		if i < 0 {
			return files // a file at the root: nothing to strip
		}
		if top == "" {
			top = n[:i]
		} else if top != n[:i] {
			return files
		}
	}
	out := make(map[string]File, len(files))
	for n, f := range files {
		out[strings.TrimPrefix(n, top+"/")] = f
	}
	return out
}
