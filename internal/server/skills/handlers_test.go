package skills_test

import (
	"archive/zip"
	"bytes"
	"encoding/json"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/johannSo/Peek/internal/server"
	"github.com/johannSo/Peek/internal/server/skills"
)

type env struct {
	t      *testing.T
	s      *server.Server
	ts     *httptest.Server
	cookie *http.Cookie
	dir    string
}

func newEnv(t *testing.T) *env {
	t.Helper()
	dir := t.TempDir()
	s, err := server.New(server.Config{DataDir: dir, DistFS: fstest.MapFS{"index.html": {Data: []byte("spa")}}})
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(s.Handler())
	t.Cleanup(func() { ts.Close(); s.DB.SQL.Close() })
	e := &env{t: t, s: s, ts: ts, dir: dir}
	resp, _ := e.do("POST", "/api/setup", `{"username":"owner","password":"supersecret","setupCode":"`+s.SetupCode()+`"}`, "", false)
	for _, c := range resp.Cookies() {
		if c.Name == "peek_session" {
			e.cookie = c
		}
	}
	if e.cookie == nil {
		t.Fatal("no session cookie")
	}
	return e
}

func (e *env) do(method, path, body, ctype string, session bool) (*http.Response, string) {
	e.t.Helper()
	req, _ := http.NewRequest(method, e.ts.URL+path, strings.NewReader(body))
	if ctype != "" {
		req.Header.Set("Content-Type", ctype)
	}
	if session {
		req.AddCookie(e.cookie)
		req.Header.Set("X-Requested-With", "peek")
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		e.t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp, string(b)
}

func (e *env) json(method, path, body string, want int) map[string]any {
	e.t.Helper()
	resp, b := e.do(method, path, body, "application/json", true)
	if resp.StatusCode != want {
		e.t.Fatalf("%s %s = %d, want %d: %s", method, path, resp.StatusCode, want, b)
	}
	var m map[string]any
	json.Unmarshal([]byte(b), &m)
	return m
}

func (e *env) upload(data []byte) (*http.Response, string) {
	e.t.Helper()
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	fw, _ := mw.CreateFormFile("file", "skill.zip")
	fw.Write(data)
	mw.Close()
	return e.do("POST", "/api/skills", buf.String(), mw.FormDataContentType(), true)
}

func zipOf(t *testing.T, files map[string]string) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for n, c := range files {
		w, _ := zw.Create(n)
		w.Write([]byte(c))
	}
	zw.Close()
	return buf.Bytes()
}

func TestUploadZipWithTopFolder(t *testing.T) {
	e := newEnv(t)
	resp, b := e.upload(zipOf(t, map[string]string{
		"my-skill-main/SKILL.md":        "---\nname: my-skill\ndescription: Does things\n---\n# Hi\n",
		"my-skill-main/scripts/run.sh":  "echo hi",
		"__MACOSX/my-skill-main/._junk": "x",
	}))
	if resp.StatusCode != 201 {
		t.Fatalf("upload = %d %s", resp.StatusCode, b)
	}
	var sk map[string]any
	json.Unmarshal([]byte(b), &sk)
	if sk["name"] != "my-skill" || sk["description"] != "Does things" || sk["sourceType"] != "upload" || sk["currentHash"] == "" || sk["usedOn"] != float64(0) {
		t.Fatalf("skill = %s", b)
	}
	id := sk["id"].(string)
	resp2, body := e.do("GET", "/api/skills/"+id+"/files", "", "", true)
	var files []map[string]any
	json.Unmarshal([]byte(body), &files)
	if resp2.StatusCode != 200 || len(files) != 2 || files[0]["path"] != "SKILL.md" || files[1]["path"] != "scripts/run.sh" {
		t.Fatalf("files = %s", body)
	}
	if _, err := os.Stat(filepath.Join(e.dir, "skills", id, sk["currentHash"].(string)+".tar.gz")); err != nil {
		t.Fatalf("blob missing: %v", err)
	}
	// duplicate name -> 409
	if resp, _ := e.upload(zipOf(t, map[string]string{"SKILL.md": "---\nname: my-skill\n---\n"})); resp.StatusCode != 409 {
		t.Fatalf("dup = %d", resp.StatusCode)
	}
	// missing SKILL.md / bad name -> 400
	if resp, _ := e.upload(zipOf(t, map[string]string{"x/readme.md": "hi"})); resp.StatusCode != 400 {
		t.Fatalf("no skill.md = %d", resp.StatusCode)
	}
	if resp, _ := e.upload(zipOf(t, map[string]string{"SKILL.md": "---\nname: Bad Name\n---\n"})); resp.StatusCode != 400 {
		t.Fatalf("bad name = %d", resp.StatusCode)
	}
	if resp, _ := e.upload([]byte("not an archive")); resp.StatusCode != 400 {
		t.Fatalf("garbage = %d", resp.StatusCode)
	}
}

func TestInlineCreateAndEdit(t *testing.T) {
	e := newEnv(t)
	sk := e.json("POST", "/api/skills", `{"name":"inline-one","description":"First","files":{"notes.md":"hello"}}`, 201)
	id := sk["id"].(string)
	h1 := sk["currentHash"].(string)
	if sk["sourceType"] != "inline" || sk["description"] != "First" {
		t.Fatalf("skill = %v", sk)
	}
	f := e.json("GET", "/api/skills/"+id+"/file?path=SKILL.md", "", 200)
	if c := f["content"].(string); !strings.Contains(c, "name: inline-one") || !strings.Contains(c, "# inline-one\n\nDescribe when and how to use this skill.\n") {
		t.Fatalf("generated SKILL.md = %q", c)
	}
	// edit: change notes, add a file, keep SKILL.md
	sk = e.json("PUT", "/api/skills/"+id+"/files", `{"files":{"notes.md":"changed","new/a.txt":"a"}}`, 200)
	h2 := sk["currentHash"].(string)
	if h2 == h1 {
		t.Fatal("edit must change hash")
	}
	if f := e.json("GET", "/api/skills/"+id+"/file?path=notes.md", "", 200); f["content"] != "changed" {
		t.Fatalf("file = %v", f)
	}
	// delete a file with null
	e.json("PUT", "/api/skills/"+id+"/files", `{"files":{"new/a.txt":null}}`, 200)
	// old version kept
	_, b := e.do("GET", "/api/skills/"+id+"/versions", "", "", true)
	var vs []map[string]any
	json.Unmarshal([]byte(b), &vs)
	if len(vs) != 3 || vs[0]["hash"] == h1 || vs[2]["hash"] != h1 {
		t.Fatalf("versions = %s", b)
	}
	svc := skills.NewService(e.s.Deps)
	if _, err := svc.Blobs.Get(id, h1); err != nil {
		t.Fatalf("old blob gone: %v", err)
	}
	// unchanged save keeps the hash
	cur := e.json("GET", "/api/skills/"+id, "", 200)["currentHash"]
	if got := e.json("PUT", "/api/skills/"+id+"/files", `{"files":{"notes.md":"changed"}}`, 200)["currentHash"]; got != cur {
		t.Fatal("no-op edit changed hash")
	}
	// SKILL.md rules
	e.json("PUT", "/api/skills/"+id+"/files", `{"files":{"SKILL.md":null}}`, 400)
	e.json("PUT", "/api/skills/"+id+"/files", `{"files":{"SKILL.md":"---\nname: renamed\n---\n"}}`, 400)
	e.json("PUT", "/api/skills/"+id+"/files", `{"files":{"../evil":"x"}}`, 400)
	// description patch rewrites frontmatter
	sk = e.json("PATCH", "/api/skills/"+id, `{"description":"Second: better"}`, 200)
	if sk["description"] != "Second: better" || sk["currentHash"] == cur {
		t.Fatalf("patch = %v", sk)
	}
	// binary file -> 415
	e.json("PUT", "/api/skills/"+id+"/files", `{"files":{"bin.dat":"a\u0000b"}}`, 200)
	e.json("GET", "/api/skills/"+id+"/file?path=bin.dat", "", 415)
	e.json("GET", "/api/skills/"+id+"/file?path=missing", "", 404)
	// invalid create
	e.json("POST", "/api/skills", `{"name":"Bad Name"}`, 400)
	e.json("POST", "/api/skills", `{"name":"inline-one"}`, 409)
	e.json("POST", "/api/skills", `{"name":"mismatch","files":{"SKILL.md":"---\nname: other\n---\n"}}`, 400)
}

func TestEditGitSkill409(t *testing.T) {
	e := newEnv(t)
	svc := skills.NewService(e.s.Deps)
	sk, err := svc.Create(t.Context(), skills.CreateParams{Name: "from-git", SourceType: skills.SourceGit, GitURL: "https://example.com/r.git", GitRef: "main"},
		map[string]skills.File{"SKILL.md": {Data: []byte("---\nname: from-git\n---\n")}})
	if err != nil {
		t.Fatal(err)
	}
	e.json("PUT", "/api/skills/"+sk.ID+"/files", `{"files":{"a":"b"}}`, 409)
	e.json("PATCH", "/api/skills/"+sk.ID, `{"description":"x"}`, 409)
	if got := e.json("GET", "/api/skills/"+sk.ID, "", 200); got["gitUrl"] != "https://example.com/r.git" || got["gitRef"] != "main" {
		t.Fatalf("skill = %v", got)
	}
}

func TestDeleteSkillRemovesBlobsAndAssignments(t *testing.T) {
	e := newEnv(t)
	sk := e.json("POST", "/api/skills", `{"name":"doomed","description":"d"}`, 201)
	id := sk["id"].(string)
	prof := e.json("POST", "/api/profiles", `{"name":"p1"}`, 201)
	e.do("PUT", "/api/profiles/"+prof["id"].(string)+"/assignments",
		`{"harness":"claude-code","itemKind":"skill","itemId":"`+id+`","effect":"include"}`, "application/json", true)
	count := func() (n int) {
		e.s.DB.SQL.QueryRow(`SELECT COUNT(*) FROM assignments WHERE item_kind='skill' AND item_id=?`, id).Scan(&n)
		return
	}
	if count() != 1 {
		t.Fatalf("assignment not created")
	}
	dir := filepath.Join(e.dir, "skills", id)
	if _, err := os.Stat(dir); err != nil {
		t.Fatal(err)
	}
	if resp, _ := e.do("DELETE", "/api/skills/"+id, "", "", true); resp.StatusCode != 204 {
		t.Fatalf("delete = %d", resp.StatusCode)
	}
	if count() != 0 {
		t.Fatal("assignments remain")
	}
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Fatalf("blob dir remains: %v", err)
	}
	var n int
	e.s.DB.SQL.QueryRow(`SELECT COUNT(*) FROM skill_versions WHERE skill_id=?`, id).Scan(&n)
	if n != 0 {
		t.Fatal("versions remain")
	}
	e.json("GET", "/api/skills/"+id, "", 404)
	e.json("DELETE", "/api/skills/"+id, "", 404)
}

func TestInlineCreateAcceptsLargeJSON(t *testing.T) {
	e := newEnv(t)
	big := strings.Repeat("x", 3<<20) // over the generic 1 MiB JSON limit
	b, _ := json.Marshal(map[string]any{"name": "big-one", "files": map[string]string{"data.txt": big}})
	e.json("POST", "/api/skills", string(b), 201)
}

func TestViewAndRestoreVersion(t *testing.T) {
	e := newEnv(t)
	sk := e.json("POST", "/api/skills", `{"name":"pdf","description":"d","files":{"SKILL.md":"---\nname: pdf\ndescription: d\n---\none\n","old.txt":"gone later"}}`, 201)
	base, v1 := "/api/skills/"+sk["id"].(string), sk["currentHash"].(string)
	v2 := e.json("PUT", base+"/files", `{"files":{"SKILL.md":"---\nname: pdf\ndescription: d\n---\ntwo\n","old.txt":null}}`, 200)["currentHash"].(string)
	if v1 == v2 {
		t.Fatal("no new version")
	}

	if f := e.json("GET", base+"/file?path=old.txt&version="+v1, "", 200); f["content"] != "gone later" {
		t.Errorf("old file: %v", f)
	}
	e.json("GET", base+"/file?path=old.txt", "", 404)
	if _, b := e.do("GET", base+"/files?version="+v1, "", "", true); !strings.Contains(b, "old.txt") {
		t.Errorf("old file list: %s", b)
	}
	e.json("GET", base+"/files?version=nope", "", 404)

	if r := e.json("POST", base+"/restore", `{"hash":"`+v1+`"}`, 200); r["currentHash"] != v1 {
		t.Errorf("restored %v, want %s", r["currentHash"], v1)
	}
	e.json("GET", base+"/file?path=old.txt", "", 200)
	e.json("POST", base+"/restore", `{"hash":"nope"}`, 404)
	e.json("POST", base+"/restore", `{}`, 400)

	// Git skills follow their repository.
	if _, err := e.s.DB.SQL.Exec(`UPDATE skills SET source_type='git'`); err != nil {
		t.Fatal(err)
	}
	e.json("POST", base+"/restore", `{"hash":"`+v2+`"}`, 409)
}
