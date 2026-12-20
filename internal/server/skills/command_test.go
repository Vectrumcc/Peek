package skills

import (
	"reflect"
	"strings"
	"testing"
)

func TestParseAddCommand(t *testing.T) {
	cases := []struct {
		in   string
		want AddSource
	}{
		{"npx skills add https://github.com/vercel-labs/skills --skill find-skills",
			AddSource{URL: "https://github.com/vercel-labs/skills", Skills: []string{"find-skills"}}},
		{"npx skills add vercel-labs/agent-skills",
			AddSource{URL: "https://github.com/vercel-labs/agent-skills"}},
		{"npx -y skills@latest add vercel-labs/agent-skills -s frontend-design skill-creator -g -a claude-code opencode -y",
			AddSource{URL: "https://github.com/vercel-labs/agent-skills", Skills: []string{"frontend-design", "skill-creator"}}},
		{"pnpm dlx skills add owner/repo@v1.2.3 --skill my-skill",
			AddSource{URL: "https://github.com/owner/repo", Ref: "v1.2.3", Skills: []string{"my-skill"}}},
		{"bunx skills add owner/repo@web-design",
			AddSource{URL: "https://github.com/owner/repo", Skills: []string{"web-design"}}},
		{"npx skills add https://github.com/vercel-labs/agent-skills/tree/main/skills/web-design-guidelines",
			AddSource{URL: "https://github.com/vercel-labs/agent-skills", Ref: "main", Subpath: "skills/web-design-guidelines"}},
		{"npx skills add https://gitlab.com/org/repo/-/tree/dev/skills/x",
			AddSource{URL: "https://gitlab.com/org/repo", Ref: "dev", Subpath: "skills/x"}},
		{"npx skills add git@github.com:vercel-labs/agent-skills.git --all",
			AddSource{URL: "https://github.com/vercel-labs/agent-skills.git", All: true}},
		{"npx skills add owner/repo --skill '*' --exclude 'legacy-*,old\\,one'",
			AddSource{URL: "https://github.com/owner/repo", All: true, Exclude: []string{"legacy-*", "old,one"}}},
		{`npx skills add owner/repo --skill "Convex Best Practices"`,
			AddSource{URL: "https://github.com/owner/repo", Skills: []string{"Convex Best Practices"}}},
		{"https://skills.sh/vercel-labs/skills/find-skills",
			AddSource{URL: "https://github.com/vercel-labs/skills", Skills: []string{"find-skills"}}},
		{"vercel-labs/skills",
			AddSource{URL: "https://github.com/vercel-labs/skills"}},
		{"https://dev.azure.com/org/project/_git/repo?path=/skills/web-design&version=GBmain",
			AddSource{URL: "https://dev.azure.com/org/project/_git/repo", Ref: "main", Subpath: "skills/web-design"}},
		{"https://git.example.com/acme/skills.git",
			AddSource{URL: "https://git.example.com/acme/skills.git"}},
	}
	for _, c := range cases {
		got, err := ParseAddCommand(c.in)
		if err != nil {
			t.Errorf("%s: %v", c.in, err)
			continue
		}
		notes := got.Notes
		got.Notes = nil
		if !reflect.DeepEqual(*got, c.want) {
			t.Errorf("%s:\n got %+v\nwant %+v", c.in, *got, c.want)
		}
		if notes == nil {
			t.Errorf("%s: notes is nil", c.in)
		}
	}
}

func TestParseAddCommandErrors(t *testing.T) {
	for _, in := range []string{"", "npx skills find react", "npx skills add ./local", "npx skills add 'https://vercel.com#@deploy'", "npx skills add", "https://skills.sh/", "ftp://x/y"} {
		if _, err := ParseAddCommand(in); err == nil {
			t.Errorf("%q: expected an error", in)
		}
	}
	a, err := ParseAddCommand("npx skills add git@github.com:o/r.git --rename x --weird")
	if err != nil || len(a.Notes) != 3 || !strings.Contains(a.Notes[2], "HTTPS") {
		t.Fatalf("notes: %+v %v", a, err)
	}
}

func TestSelect(t *testing.T) {
	found := []Found{
		{Path: "skills/find-skills", Name: "find-skills"},
		{Path: "skills/web-design-guidelines", Name: "web-design-guidelines"},
		{Path: "skills/convex", Name: "convex-best-practices"},
		{Path: "legacy/old", Name: "legacy-old"},
	}
	cases := []struct {
		a         AddSource
		sel       []string
		explicit  bool
		unmatched []string
	}{
		{AddSource{}, []string{"skills/find-skills", "skills/web-design-guidelines", "skills/convex", "legacy/old"}, false, nil},
		{AddSource{Skills: []string{"find-skills"}}, []string{"skills/find-skills"}, true, nil},
		{AddSource{Skills: []string{"Convex Best Practices", "nope"}}, []string{"skills/convex"}, true, []string{"nope"}},
		{AddSource{Skills: []string{"web-*"}}, []string{"skills/web-design-guidelines"}, true, nil},
		{AddSource{All: true, Exclude: []string{"legacy-*"}}, []string{"skills/find-skills", "skills/web-design-guidelines", "skills/convex"}, true, nil},
		{AddSource{Subpath: "skills/convex"}, []string{"skills/convex"}, true, nil},
		{AddSource{Subpath: "skills"}, []string{"skills/find-skills", "skills/web-design-guidelines", "skills/convex"}, true, nil},
	}
	for i, c := range cases {
		sel, explicit, un := c.a.Select(found)
		if !reflect.DeepEqual(sel, c.sel) || explicit != c.explicit || !reflect.DeepEqual(un, c.unmatched) {
			t.Errorf("case %d: got %v %v %v, want %v %v %v", i, sel, explicit, un, c.sel, c.explicit, c.unmatched)
		}
	}
}
