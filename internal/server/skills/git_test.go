package skills_test

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/johannSo/ai-head/internal/server/skills"
)

func gitRun(t *testing.T, dir string, args ...string) {
	t.Helper()
	full := append([]string{"-c", "user.name=t", "-c", "user.email=t@example.com", "-c", "commit.gpgsign=false"}, args...)
	cmd := exec.Command("git", full...)
	cmd.Dir = dir
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
}

func writeTree(t *testing.T, root string, files map[string]string) {
	t.Helper()
	for p, c := range files {
		full := filepath.Join(root, p)
		os.MkdirAll(filepath.Dir(full), 0o755)
		if err := os.WriteFile(full, []byte(c), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

// newRepo creates a committed repo and returns its file:// URL and dir.
func newRepo(t *testing.T, files map[string]string) (string, string) {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
	dir := t.TempDir()
	gitRun(t, dir, "init", "-b", "main")
	writeTree(t, dir, files)
	gitRun(t, dir, "add", "-A")
	gitRun(t, dir, "commit", "-m", "init")
	return "file://" + dir, dir
}

func skillMD(name, desc string) string {
	return "---\nname: " + name + "\ndescription: " + desc + "\n---\n# body\n"
}

func TestScanFindsNestedSkills(t *testing.T) {
	url, _ := newRepo(t, map[string]string{
		"alpha/SKILL.md":            skillMD("alpha", "first"),
		"group/beta/SKILL.md":       skillMD("beta", "second"),
		"group/beta/scripts/run.sh": "echo",
		"node_modules/pkg/SKILL.md": skillMD("ignored", "x"),
		"docs/readme.md":            "no skill",
		"nofront/SKILL.md":          "# no frontmatter\n",
		"Fallback_Dir/SKILL.md":     "---\ndescription: d\n---\nbody\n",
	})
	found, err := skills.Scan(context.Background(), url, "", "")
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]string{}
	for _, f := range found {
		got[f.Path] = f.Name + "|" + f.Description
	}
	want := map[string]string{"alpha": "alpha|first", "group/beta": "beta|second", "Fallback_Dir": "fallback-dir|", "nofront": "nofront|"}
	for p, v := range want {
		if got[p] != v {
			t.Errorf("path %s = %q, want %q (all: %v)", p, got[p], v, got)
		}
	}
	if len(got) != len(want) {
		t.Errorf("found %v", got)
	}
}

func TestScanBadURLError(t *testing.T) {
	ctx := context.Background()
	for _, u := range []string{"", "ftp://x/y", "git@github.com:a/b.git", "/etc/passwd", "file:///nonexistent/repo-xyz"} {
		if _, err := skills.Scan(ctx, u, "", ""); err == nil {
			t.Errorf("Scan(%q) succeeded", u)
		}
	}
	if _, err := skills.Scan(ctx, "https://example.com/x.git", "--upload-pack=evil", ""); err == nil {
		t.Error("bad ref accepted")
	}
}

func importGit(e *env, url string, paths ...string) map[string]any {
	b, _ := json.Marshal(map[string]any{"url": url, "ref": "", "paths": paths})
	return e.json("POST", "/api/skills/git/import", string(b), 200)
}

func TestImportThenRefreshPicksUpNewCommit(t *testing.T) {
	url, dir := newRepo(t, map[string]string{
		"s1/SKILL.md": skillMD("s1", "one"),
		"s2/SKILL.md": skillMD("s2", "two"),
		"s3/SKILL.md": "# broken\n",
	})
	e := newEnv(t)
	scan := e.json("POST", "/api/skills/git/scan", `{"url":"`+url+`","ref":""}`, 200)
	if n := len(scan["skills"].([]any)); n != 3 {
		t.Fatalf("scan = %v", scan)
	}
	res := importGit(e, url, "s1", "s2", "s3", "missing")
	created := res["created"].([]any)
	if len(created) != 2 {
		t.Fatalf("import = %v", res)
	}
	sk := created[0].(map[string]any)
	if sk["sourceType"] != "git" || sk["gitSubpath"] != "s1" || sk["gitUrl"] != url || sk["currentHash"] == "" || sk["description"] != "one" {
		t.Fatalf("skill = %v", sk)
	}
	if skipped := res["skipped"].([]any); len(skipped) != 2 {
		t.Fatalf("skipped = %v", skipped)
	}
	// Importing again: names exist.
	again := importGit(e, url, "s1")
	if sk := again["skipped"].([]any); len(sk) != 1 || sk[0].(map[string]any)["reason"] != "name exists" {
		t.Fatalf("again = %v", again)
	}

	// A device with s1 assigned must be notified on change.
	id, hash1 := sk["id"].(string), sk["currentHash"].(string)
	e.s.DB.SQL.Exec(`INSERT INTO devices(id,name,harnesses,token_hash,created_at) VALUES('dev1','dev1','["codex"]','th',1)`)
	e.s.DB.SQL.Exec(`INSERT INTO assignments(id,scope_kind,scope_id,harness,item_kind,item_id,effect) VALUES('a1','device','dev1','codex','skill',?,'include')`, id)
	ch, cancel := e.s.Events.Subscribe("dev1")
	defer cancel()

	writeTree(t, dir, map[string]string{"s1/SKILL.md": skillMD("s1", "one changed"), "s1/new.txt": "n"})
	gitRun(t, dir, "add", "-A")
	gitRun(t, dir, "commit", "-m", "change")

	out := e.json("POST", "/api/skills/"+id+"/refresh", "", 200)
	if out["currentHash"] == hash1 || out["description"] != "one changed" || out["lastError"] != "" || out["lastCheckedAt"].(float64) == 0 {
		t.Fatalf("refresh = %v", out)
	}
	select {
	case <-ch:
	case <-time.After(2 * time.Second):
		t.Fatal("device not notified")
	}
	_, body := e.do("GET", "/api/skills/"+id+"/versions", "", "", true)
	if strings.Count(body, `"hash"`) != 2 {
		t.Fatalf("versions = %s", body)
	}
	_, body = e.do("GET", "/api/activity?kind=skill", "", "", true)
	if !strings.Contains(body, "updated from git") {
		t.Fatalf("activity = %s", body)
	}
}

func TestRefreshUnchangedNoNewVersion(t *testing.T) {
	url, _ := newRepo(t, map[string]string{"s1/SKILL.md": skillMD("s1", "one")})
	e := newEnv(t)
	res := importGit(e, url, "s1")
	id := res["created"].([]any)[0].(map[string]any)["id"].(string)
	svc := skills.NewService(e.s.Deps)
	if err := svc.RefreshGroup(context.Background(), url, ""); err != nil {
		t.Fatal(err)
	}
	_, body := e.do("GET", "/api/skills/"+id+"/versions", "", "", true)
	if strings.Count(body, `"hash"`) != 1 {
		t.Fatalf("versions = %s", body)
	}
}

func TestRefreshRecordsAndClearsError(t *testing.T) {
	url, dir := newRepo(t, map[string]string{"s1/SKILL.md": skillMD("s1", "one")})
	e := newEnv(t)
	id := importGit(e, url, "s1")["created"].([]any)[0].(map[string]any)["id"].(string)
	svc := skills.NewService(e.s.Deps)

	os.Rename(dir, dir+"-gone")
	e.json("POST", "/api/skills/"+id+"/refresh", "", 502)
	if sk := e.json("GET", "/api/skills/"+id, "", 200); sk["lastError"] == "" || sk["lastCheckedAt"].(float64) == 0 {
		t.Fatalf("skill = %v", sk)
	}
	os.Rename(dir+"-gone", dir)
	if err := svc.RefreshGroup(context.Background(), url, ""); err != nil {
		t.Fatal(err)
	}
	if sk := e.json("GET", "/api/skills/"+id, "", 200); sk["lastError"] != "" {
		t.Fatalf("error not cleared: %v", sk)
	}
}

func TestRefreshNonGitIs409AndRoutesDontCollide(t *testing.T) {
	e := newEnv(t)
	sk := e.json("POST", "/api/skills", `{"name":"inl","files":{}}`, 201)
	e.json("POST", "/api/skills/"+sk["id"].(string)+"/refresh", "", 409)
	e.json("POST", "/api/skills/git/scan", `{"url":"ftp://x","ref":""}`, 400)
	e.json("POST", "/api/skills/nope/refresh", "", 404)
}

func TestPollMinutesSetting(t *testing.T) {
	e := newEnv(t)
	svc := skills.NewService(e.s.Deps)
	if n := svc.PollMinutes(context.Background()); n != 60 {
		t.Fatalf("default = %d", n)
	}
	e.s.DB.SQL.Exec(`INSERT INTO settings(key,value) VALUES('git_poll_minutes','15')`)
	if n := svc.PollMinutes(context.Background()); n != 15 {
		t.Fatalf("n = %d", n)
	}
}
