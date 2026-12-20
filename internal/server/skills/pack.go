// Package skills packages, stores and serves Agent Skills (directories with a
// SKILL.md) and exposes the upload / inline-edit API.
package skills

import (
	"archive/zip"
	"bytes"
	"errors"
	"io/fs"
	"strings"

	"github.com/johannSo/ai-head/internal/skillpack"
)

// File is one file of a skill (see skillpack.File).
type File = skillpack.File

// unzip reads a zip archive with the same restrictions as Unpack.
func unzip(data []byte) (map[string]File, error) {
	zr, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		return nil, err
	}
	if len(zr.File) > skillpack.MaxFiles*2 {
		return nil, errors.New("too many files")
	}
	out := map[string]File{}
	var l skillpack.Limiter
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
		name, err := skillpack.CleanPath(zf.Name)
		if err != nil {
			return nil, err
		}
		rc, err := zf.Open()
		if err != nil {
			return nil, err
		}
		b, err := l.ReadLimited(rc)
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
		files, err = skillpack.Unpack(data)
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
