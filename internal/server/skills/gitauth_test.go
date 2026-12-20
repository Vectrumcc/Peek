package skills_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/cgi"
	"net/http/httptest"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/johannSo/ai-head/internal/server/skills"
)

func TestSplitGitURL(t *testing.T) {
	cases := []struct {
		raw, token, clean, user, pass string
		auth                          bool
	}{
		{"https://example.com/a/b.git", "", "https://example.com/a/b.git", "", "", false},
		{"https://bob:s3cret@example.com/a/b.git", "", "https://example.com/a/b.git", "bob", "s3cret", true},
		{"https://ghp_tok@example.com/a/b.git", "", "https://example.com/a/b.git", "x-access-token", "ghp_tok", true},
		{" https://example.com/a/b.git ", "tok", "https://example.com/a/b.git", "x-access-token", "tok", true},
		{"https://bob:old@example.com/a/b.git", "new", "https://example.com/a/b.git", "bob", "new", true},
		{"https://bob:p%40ss@example.com/r", "", "https://example.com/r", "bob", "p@ss", true},
	}
	for _, c := range cases {
		clean, auth, err := skills.SplitGitURL(c.raw, c.token)
		if err != nil || clean != c.clean || (auth != nil) != c.auth {
			t.Fatalf("%q: %q %+v %v", c.raw, clean, auth, err)
		}
		if auth != nil && (auth.Username != c.user || auth.Password != c.pass) {
			t.Fatalf("%q: auth %+v", c.raw, auth)
		}
	}
}

// privateRepo serves a git repo over smart HTTP (git http-backend) behind
// basic auth bob:<pass>.
func privateRepo(t *testing.T, pass string, files map[string]string) (url, dir string) {
	t.Helper()
	_, dir = newRepo(t, files)
	out, err := exec.Command("git", "--exec-path").Output()
	if err != nil {
		t.Skip("git exec path unknown")
	}
	backend := filepath.Join(strings.TrimSpace(string(out)), "git-http-backend")
	h := &cgi.Handler{Path: backend, Env: []string{"GIT_PROJECT_ROOT=" + filepath.Dir(dir), "GIT_HTTP_EXPORT_ALL=1"}}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		u, p, ok := r.BasicAuth()
		if !ok || u != "bob" || p != pass {
			w.Header().Set("WWW-Authenticate", `Basic realm="git"`)
			http.Error(w, "auth required", 401)
			return
		}
		h.ServeHTTP(w, r)
	}))
	t.Cleanup(srv.Close)
	return srv.URL + "/" + filepath.Base(dir), dir
}

func TestPrivateGitImportStoresSealedCredentials(t *testing.T) {
	const pass = "tok-SECRET-123"
	repoURL, dir := privateRepo(t, pass, map[string]string{"s1/SKILL.md": skillMD("s1", "one")})
	withCreds := strings.Replace(repoURL, "http://", "http://bob:"+pass+"@", 1)
	e := newEnv(t)

	// Without credentials the clone fails.
	e.json("POST", "/api/skills/git/scan", `{"url":"`+repoURL+`","ref":""}`, 502)
	// Credentials in the URL work for scan and import.
	if scan := e.json("POST", "/api/skills/git/scan", `{"url":"`+withCreds+`","ref":""}`, 200); len(scan["skills"].([]any)) != 1 {
		t.Fatalf("scan = %v", scan)
	}
	res := importGit(e, withCreds, "s1")
	sk := res["created"].([]any)[0].(map[string]any)
	if sk["gitUrl"] != repoURL || sk["hasCredentials"] != true {
		t.Fatalf("skill = %v", sk)
	}
	var gitURL, enc string
	e.s.DB.SQL.QueryRow(`SELECT git_url, git_auth_enc FROM skills WHERE id=?`, sk["id"]).Scan(&gitURL, &enc)
	if gitURL != repoURL || enc == "" || strings.Contains(enc, pass) {
		t.Fatalf("stored url=%q enc=%q", gitURL, enc)
	}
	_, list := e.do("GET", "/api/skills", "", "", true)
	if strings.Contains(list, pass) || strings.Contains(list, "bob") {
		t.Fatalf("credentials leaked: %s", list)
	}

	// Refresh clones with the stored credentials.
	writeTree(t, dir, map[string]string{"s1/SKILL.md": skillMD("s1", "changed")})
	gitRun(t, dir, "add", "-A")
	gitRun(t, dir, "commit", "-m", "c")
	gitRun(t, dir, "update-server-info")
	out := e.json("POST", "/api/skills/"+sk["id"].(string)+"/refresh", "", 200)
	if out["description"] != "changed" || out["lastError"] != "" {
		t.Fatalf("refresh = %v", out)
	}
}

func TestPrivateGitImportWithTokenField(t *testing.T) {
	const pass = "tok-FIELD-456"
	repoURL, _ := privateRepo(t, pass, map[string]string{"SKILL.md": skillMD("root-skill", "r")})
	e := newEnv(t)
	// The token field alone uses a default username, which this server rejects;
	// a username from the URL is kept.
	userURL := strings.Replace(repoURL, "http://", "http://bob@", 1)
	b, _ := json.Marshal(map[string]any{"url": userURL, "ref": "", "token": pass, "paths": []string{"."}})
	res := e.json("POST", "/api/skills/git/import", string(b), 200)
	sk := res["created"].([]any)[0].(map[string]any)
	if sk["gitUrl"] != repoURL || sk["hasCredentials"] != true {
		t.Fatalf("skill = %v", sk)
	}
	// A wrong token fails without echoing it.
	b, _ = json.Marshal(map[string]any{"url": userURL, "ref": "", "token": "wrong-TOKEN-789"})
	_, body := e.do("POST", "/api/skills/git/scan", string(b), "application/json", true)
	if strings.Contains(body, "wrong-TOKEN-789") {
		t.Fatalf("token echoed: %s", body)
	}
}

func TestMigrateGitCredentialsFromURL(t *testing.T) {
	e := newEnv(t)
	e.s.DB.SQL.Exec(`INSERT INTO skills(id,name,description,source_type,git_url,created_at,updated_at)
		VALUES('k1','legacy','','git','https://bob:hunter2@git.example.com/r.git',1,1)`)
	if err := skills.NewService(e.s.Deps).MigrateGitCredentials(context.Background()); err != nil {
		t.Fatal(err)
	}
	var gitURL, enc string
	e.s.DB.SQL.QueryRow(`SELECT git_url, git_auth_enc FROM skills WHERE id='k1'`).Scan(&gitURL, &enc)
	if gitURL != "https://git.example.com/r.git" || enc == "" || strings.Contains(enc, "hunter2") {
		t.Fatalf("url=%q enc=%q", gitURL, enc)
	}
	b, _ := e.s.Box.Open(enc)
	var a skills.GitAuth
	if json.Unmarshal(b, &a) != nil || a.Username != "bob" || a.Password != "hunter2" {
		t.Fatalf("auth = %s", b)
	}
	if sk := e.json("GET", "/api/skills/k1", "", 200); sk["hasCredentials"] != true || sk["gitUrl"] != gitURL {
		t.Fatalf("skill = %v", sk)
	}
}

func TestDeleteSkillNotifiesAfterCommit(t *testing.T) {
	e := newEnv(t)
	sk := e.json("POST", "/api/skills", `{"name":"gone","files":{"SKILL.md":"---\nname: gone\ndescription: d\n---\n"}}`, 201)
	id := sk["id"].(string)
	e.s.DB.SQL.Exec(`INSERT INTO devices(id,name,harnesses,token_hash,created_at) VALUES('dev1','dev1','["codex"]','th',1)`)
	e.s.DB.SQL.Exec(`INSERT INTO assignments(id,scope_kind,scope_id,harness,item_kind,item_id,effect) VALUES('a1','device','dev1','codex','skill',?,'include')`, id)
	seen := make(chan int, 1)
	e.s.Events.OnNotify(func(dev string) {
		if dev == "dev1" {
			var n int
			e.s.DB.SQL.QueryRow(`SELECT COUNT(*) FROM skills WHERE id=?`, id).Scan(&n)
			seen <- n
		}
	})
	e.do("DELETE", "/api/skills/"+id, "", "", true)
	select {
	case n := <-seen:
		if n != 0 {
			t.Fatal("notified before the delete was committed")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("device not notified")
	}
}
