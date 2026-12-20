package skills_test

import (
	"encoding/json"
	"fmt"
	"testing"
)

func TestGitResolve(t *testing.T) {
	e := newEnv(t)
	url, _ := newRepo(t, map[string]string{
		"skills/find-skills/SKILL.md": skillMD("find-skills", "find"),
		"skills/other/SKILL.md":       skillMD("other", "x"),
	})
	body := func(cmd string) string {
		b, _ := json.Marshal(map[string]string{"command": cmd})
		return string(b)
	}

	r := e.json("POST", "/api/skills/git/resolve", body(fmt.Sprintf("npx skills add %s --skill find-skills -g -y", url)), 200)
	if r["url"] != url || r["auto"] != true || fmt.Sprint(r["selected"]) != "[skills/find-skills]" || len(r["skills"].([]any)) != 2 {
		t.Fatalf("named skill: %v", r)
	}

	r = e.json("POST", "/api/skills/git/resolve", body("npx skills add "+url), 200)
	if r["auto"] != false || len(r["selected"].([]any)) != 2 {
		t.Fatalf("no skill named: %v", r)
	}

	r = e.json("POST", "/api/skills/git/resolve", body(fmt.Sprintf("npx skills add %s --skill nope", url)), 200)
	if r["auto"] != false || len(r["selected"].([]any)) != 0 || len(r["notes"].([]any)) != 1 {
		t.Fatalf("unknown skill: %v", r)
	}

	e.json("POST", "/api/skills/git/resolve", body("npx skills find x"), 400)
}
