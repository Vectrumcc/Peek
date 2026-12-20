package skills_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"path"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/johannSo/ai-head/internal/protocol"
	"github.com/johannSo/ai-head/internal/server/agent"
	"github.com/johannSo/ai-head/internal/server/skills"
)

func TestConcurrentFilePut(t *testing.T) {
	e := newEnv(t)
	sk := e.json("POST", "/api/skills", `{"name":"busy","files":{"keep.md":"k"}}`, 201)
	id := sk["id"].(string)
	const n = 12
	var wg sync.WaitGroup
	codes := make([]int, n)
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			resp, _ := e.do("PUT", "/api/skills/"+id+"/files", fmt.Sprintf(`{"files":{"f%d.md":"content %d"}}`, i, i), "application/json", true)
			codes[i] = resp.StatusCode
		}()
	}
	wg.Wait()
	for i, c := range codes {
		if c != 200 {
			t.Fatalf("put %d = %d", i, c)
		}
	}
	for i := 0; i < n; i++ {
		f := e.json("GET", fmt.Sprintf("/api/skills/%s/file?path=f%d.md", id, i), "", 200)
		if f["content"] != fmt.Sprintf("content %d", i) {
			t.Fatalf("file f%d lost: %v", i, f)
		}
	}
	e.json("GET", "/api/skills/"+id+"/file?path=keep.md", "", 200)
}

type version struct {
	Hash      string `json:"hash"`
	CreatedAt int64  `json:"createdAt"`
}

func TestRevertToOlderHashRefreshesCreatedAt(t *testing.T) {
	e := newEnv(t)
	id := e.json("POST", "/api/skills", `{"name":"flip","files":{"n.md":"seed"}}`, 201)["id"].(string)
	put := func(content string) string {
		time.Sleep(3 * time.Millisecond) // created_at has millisecond resolution
		return e.json("PUT", "/api/skills/"+id+"/files", `{"files":{"n.md":"`+content+`"}}`, 200)["currentHash"].(string)
	}
	ha := put("a")
	hb := put("b")
	if got := put("a"); got != ha {
		t.Fatalf("reverting to the same content must give the same hash: %s vs %s", got, ha)
	}
	_, body := e.do("GET", "/api/skills/"+id+"/versions", "", "", true)
	var vs []version
	json.Unmarshal([]byte(body), &vs)
	if len(vs) != 3 || vs[0].Hash != ha || vs[1].Hash != hb || vs[0].CreatedAt <= vs[1].CreatedAt {
		t.Fatalf("the reverted version must be the newest: %s", body)
	}
}

func TestScanRootSkillNamedFromRepoNotDot(t *testing.T) {
	url, dir := newRepo(t, map[string]string{"SKILL.md": "# no frontmatter at all\n"})
	found, err := skills.Scan(context.Background(), url, "", "")
	if err != nil {
		t.Fatal(err)
	}
	if len(found) != 1 || found[0].Path != "." || found[0].Name == "." || found[0].Name != path.Base(dir) {
		t.Fatalf("found = %+v, want name %q", found, path.Base(dir))
	}
}

func TestConcurrentRefreshLogsOnce(t *testing.T) {
	url, dir := newRepo(t, map[string]string{"s1/SKILL.md": skillMD("s1", "one")})
	e := newEnv(t)
	res := importGit(e, url, "s1")
	id := res["created"].([]any)[0].(map[string]any)["id"].(string)
	writeTree(t, dir, map[string]string{"s1/SKILL.md": skillMD("s1", "two")})
	gitRun(t, dir, "add", "-A")
	gitRun(t, dir, "commit", "-m", "change")

	svc := skills.NewService(e.s.Deps)
	var wg sync.WaitGroup
	for i := 0; i < 6; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, err := svc.RefreshSkill(context.Background(), id); err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	var n int
	e.s.DB.SQL.QueryRow(`SELECT COUNT(*) FROM activity WHERE kind='skill' AND message LIKE '%updated from git%'`).Scan(&n)
	if n != 1 {
		t.Fatalf("%d 'updated from git' entries, want 1", n)
	}
}

func TestGitTokenWithLineBreakRejected(t *testing.T) {
	e := newEnv(t)
	for _, body := range []string{
		`{"url":"https://example.com/x.git","token":"abc\ndef: injected","paths":["."]}`,
		`{"url":"https://example.com/x.git","token":"abc\rdef","paths":["."]}`,
		`{"url":"https://user:p%0Aw@example.com/x.git","paths":["."]}`,
	} {
		resp, b := e.do("POST", "/api/skills/git/import", body, "application/json", true)
		if resp.StatusCode != http.StatusBadRequest || !strings.Contains(b, "token contains a line break") {
			t.Fatalf("import %s = %d %s", body, resp.StatusCode, b)
		}
	}
	resp, b := e.do("POST", "/api/skills/git/scan", `{"url":"https://example.com/x.git","token":"a\nb"}`, "application/json", true)
	if resp.StatusCode != http.StatusBadRequest || !strings.Contains(b, "token contains a line break") {
		t.Fatalf("scan = %d %s", resp.StatusCode, b)
	}
}

// A folder name that differs from the SKILL.md name must not leak into the
// skill's name: devices get (and install under) the frontmatter name.
func TestFrontmatterNameWinsOverFolderName(t *testing.T) {
	url, _ := newRepo(t, map[string]string{"Some_Folder/SKILL.md": skillMD("real-name", "d")})
	e := newEnv(t)
	res := importGit(e, url, "Some_Folder")
	created := res["created"].([]any)
	if len(created) != 1 {
		t.Fatalf("import = %v", res)
	}
	sk := created[0].(map[string]any)
	if sk["name"] != "real-name" {
		t.Fatalf("skill name = %v", sk["name"])
	}
	e.s.DB.SQL.Exec(`INSERT INTO devices(id,name,harnesses,token_hash,created_at) VALUES('dev1','dev1','["codex"]','th',1)`)
	e.s.DB.SQL.Exec(`INSERT INTO assignments(id,scope_kind,scope_id,harness,item_kind,item_id,effect) VALUES('a1','device','dev1','codex','skill',?,'include')`, sk["id"])
	st, err := agent.BuildState(context.Background(), e.s.Deps, "http://hub.test", "dev1")
	if err != nil {
		t.Fatal(err)
	}
	refs := st.Harnesses[protocol.Codex].Skills
	if len(refs) != 1 || refs[0].Name != "real-name" || !strings.Contains(refs[0].URL, "/skills/real-name/") {
		t.Fatalf("refs = %+v", refs)
	}
}

func TestConcurrentSaveVersionReportsChangeOnce(t *testing.T) {
	e := newEnv(t)
	id := e.json("POST", "/api/skills", `{"name":"once"}`, 201)["id"].(string)
	svc := skills.NewService(e.s.Deps)
	files := map[string]skills.File{"SKILL.md": {Data: []byte(skillMD("once", "changed")), Mode: 0o644}}
	var wg sync.WaitGroup
	var mu sync.Mutex
	changed := 0
	for i := 0; i < 20; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, ch, err := svc.SaveVersion(context.Background(), id, files)
			if err != nil {
				t.Error(err)
			}
			if ch {
				mu.Lock()
				changed++
				mu.Unlock()
			}
		}()
	}
	wg.Wait()
	if changed != 1 {
		t.Fatalf("%d saves reported a change, want 1", changed)
	}
}
