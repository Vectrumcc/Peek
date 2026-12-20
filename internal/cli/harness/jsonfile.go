package harness

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/tailscale/hujson"

	"github.com/johannSo/ai-head/internal/protocol"
)

// readConfig reads a config file. A missing file is not an error: exists is
// false and data nil.
func readConfig(path string) (data []byte, mode os.FileMode, exists bool, err error) {
	data, err = os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, 0, false, nil
	}
	if err != nil {
		return nil, 0, false, err
	}
	st, err := os.Stat(path)
	if err != nil {
		return nil, 0, false, err
	}
	return data, st.Mode().Perm(), true, nil
}

// writeConfig atomically replaces path. An existing file keeps its mode and,
// if path is a symlink (dotfile managers), the link target is written.
// newMode applies only when the file does not exist yet. When secret is set
// (the content holds a token or MCP env/headers), group/other permissions of
// an existing file are dropped (0644 becomes 0600).
func writeConfig(path string, data []byte, newMode os.FileMode, secret bool) error {
	if real, err := filepath.EvalSymlinks(path); err == nil {
		path = real
	}
	mode := newMode
	if st, err := os.Stat(path); err == nil {
		mode = st.Mode().Perm()
		if secret {
			mode &^= 0o077
		}
	}
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, "."+filepath.Base(path)+".aihead-*.tmp")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if err := tmp.Chmod(mode); err != nil {
		tmp.Close()
		return err
	}
	if _, err := tmp.Write(data); err != nil {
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
	return os.Rename(tmp.Name(), path)
}

// hasSecret reports whether an MCP entry carries values that may be secret.
func hasSecret(e protocol.MCPEntry) bool { return len(e.Env) > 0 || len(e.Headers) > 0 }

// jsonDoc edits a JSON/JSONC object document in place with RFC 6902 patches
// (via hujson) so comments, key order and formatting outside the edited
// members survive. Inserted members are indented to match their siblings.
type jsonDoc struct {
	root hujson.Value
	unit string // one indentation level
}

func parseJSONDoc(b []byte) (*jsonDoc, error) {
	if len(bytes.TrimSpace(b)) == 0 {
		b = []byte("{}\n")
	}
	v, err := hujson.Parse(b)
	if err != nil {
		return nil, err
	}
	if _, ok := v.Value.(*hujson.Object); !ok {
		return nil, errors.New("top-level value is not an object")
	}
	d := &jsonDoc{root: v, unit: "  "}
	if obj := v.Value.(*hujson.Object); len(obj.Members) > 0 {
		if ind, ok := lineIndent(obj.Members[0].Name.BeforeExtra); ok && ind != "" {
			d.unit = ind
		}
	}
	return d, nil
}

func (d *jsonDoc) bytes() []byte { return d.root.Pack() }

// pointer builds an RFC 6901 JSON pointer.
func pointer(path []string) string {
	var b strings.Builder
	for _, p := range path {
		b.WriteByte('/')
		b.WriteString(strings.NewReplacer("~", "~0", "/", "~1").Replace(p))
	}
	return b.String()
}

// get decodes the value at path into out; found is false if it is absent.
func (d *jsonDoc) get(path []string, out any) (found bool, err error) {
	v := d.root.Find(pointer(path))
	if v == nil {
		return false, nil
	}
	c := v.Clone()
	c.Standardize()
	if err := json.Unmarshal(c.Pack(), out); err != nil {
		return true, fmt.Errorf("%s: %w", pointer(path), err)
	}
	return true, nil
}

// getString returns the string at path, or "" if absent or not a string.
func (d *jsonDoc) getString(path ...string) string {
	var s string
	if _, err := d.get(path, &s); err != nil {
		return ""
	}
	return s
}

// set writes val at path, creating missing parent objects.
func (d *jsonDoc) set(path []string, val any) error {
	cur := &d.root
	indent := ""
	for i, name := range path {
		obj, ok := cur.Value.(*hujson.Object)
		if !ok {
			return fmt.Errorf("%s is not an object", pointer(path[:i]))
		}
		idx := memberIndex(obj, name)
		if idx < 0 {
			return d.insert(obj, path[:i+1], wrap(path[i+1:], val), indent)
		}
		indent = memberIndent(obj, idx, indent+d.unit)
		if i == len(path)-1 {
			return d.patch("replace", pointer(path), val, indent)
		}
		cur = &obj.Members[idx].Value
	}
	return errors.New("empty path")
}

// insert adds a new last member to obj (at ptrPath) whose parent is
// indented by parentIndent, and lays it out on its own line.
func (d *jsonDoc) insert(obj *hujson.Object, ptrPath []string, val any, parentIndent string) error {
	indent := parentIndent + d.unit
	for i := range obj.Members {
		if ind, ok := lineIndent(obj.Members[i].Name.BeforeExtra); ok {
			indent = ind
			break
		}
	}
	if err := d.patch("add", pointer(ptrPath), val, indent); err != nil {
		return err
	}
	m := &obj.Members[len(obj.Members)-1]
	m.Name.BeforeExtra = append(trimRightSpace(m.Name.BeforeExtra), "\n"+indent...)
	m.Value.BeforeExtra = hujson.Extra(" ")
	if !bytes.Contains(obj.AfterExtra, []byte("\n")) {
		obj.AfterExtra = append(trimRightSpace(obj.AfterExtra), "\n"+parentIndent...)
	}
	return nil
}

// remove deletes the member at path; absent paths are a no-op.
func (d *jsonDoc) remove(path ...string) error {
	if d.root.Find(pointer(path)) == nil {
		return nil
	}
	ptr, _ := json.Marshal(pointer(path))
	return d.root.Patch([]byte(`[{"op":"remove","path":` + string(ptr) + `}]`))
}

// removeIfEmpty removes the object at path if it has no members left.
func (d *jsonDoc) removeIfEmpty(path ...string) error {
	v := d.root.Find(pointer(path))
	if v == nil {
		return nil
	}
	if obj, ok := v.Value.(*hujson.Object); ok && len(obj.Members) == 0 {
		return d.remove(path...)
	}
	return nil
}

func (d *jsonDoc) patch(op, ptr string, val any, indent string) error {
	text, err := json.MarshalIndent(val, indent, d.unit)
	if err != nil {
		return err
	}
	p, _ := json.Marshal(ptr)
	return d.root.Patch([]byte(`[{"op":"` + op + `","path":` + string(p) + `,"value":` + string(text) + `}]`))
}

// wrap nests val in objects keyed by path: wrap([a b], v) = {a: {b: v}}.
func wrap(path []string, val any) any {
	for i := len(path) - 1; i >= 0; i-- {
		val = map[string]any{path[i]: val}
	}
	return val
}

func memberIndex(obj *hujson.Object, name string) int {
	for i, m := range obj.Members {
		if lit, ok := m.Name.Value.(hujson.Literal); ok && lit.String() == name {
			return i
		}
	}
	return -1
}

// memberIndent is the indentation of member idx, or fallback if the member
// does not start on its own line.
func memberIndent(obj *hujson.Object, idx int, fallback string) string {
	if ind, ok := lineIndent(obj.Members[idx].Name.BeforeExtra); ok {
		return ind
	}
	return fallback
}

// lineIndent returns the whitespace after the last newline of extra.
func lineIndent(extra hujson.Extra) (string, bool) {
	i := bytes.LastIndexByte(extra, '\n')
	if i < 0 {
		return "", false
	}
	tail := extra[i+1:]
	if len(bytes.TrimLeft(tail, " \t")) != 0 {
		return "", false
	}
	return string(tail), true
}

func trimRightSpace(b hujson.Extra) hujson.Extra {
	return hujson.Extra(bytes.TrimRight(b, " \t\r\n"))
}
