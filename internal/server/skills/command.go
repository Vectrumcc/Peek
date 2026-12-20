package skills

import (
	"fmt"
	"net/url"
	"path"
	"regexp"
	"strings"

	"github.com/johannSo/ai-head/internal/shellwords"
)

// AddSource is what a pasted `npx skills add ...` command (or a bare source:
// owner/repo, a repository URL, a skills.sh page) asks for.
type AddSource struct {
	URL     string   // https clone URL
	Ref     string   // branch, tag or commit; empty for the default branch
	Subpath string   // a skill folder inside the repo, from a /tree/ URL
	Skills  []string // skill names or globs from --skill / @skill
	All     bool     // --all or --skill '*'
	Exclude []string // --exclude names or globs
	Notes   []string
}

var (
	ownerRepo = regexp.MustCompile(`^[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+$`)
	refLike   = regexp.MustCompile(`^(v?\d+(\.\d+)*([-+.][0-9A-Za-z.-]+)?|[0-9a-f]{7,40}|main|master|HEAD)$`)
	scpLike   = regexp.MustCompile(`^[A-Za-z0-9_.-]+@([A-Za-z0-9.-]+):(.+)$`)
)

// launchers run a package: npx skills add, bunx skills add, pnpm dlx skills add.
var launchers = map[string]int{"npx": 1, "bunx": 1, "pnpx": 1, "pnpm": 2, "yarn": 2, "bun": 2, "npm": 2}

// ParseAddCommand reads a pasted skills.sh install command or source.
func ParseAddCommand(input string) (*AddSource, error) {
	words, err := shellwords.Split(input)
	if err != nil {
		return nil, InvalidError("can't read the command: " + err.Error())
	}
	words = stripLauncher(words)
	if len(words) == 0 {
		return nil, InvalidError("paste a `npx skills add <source>` command, owner/repo or a repository URL")
	}
	pkg := words[0]
	if strings.HasPrefix(pkg, "/") || strings.HasPrefix(pkg, "./") { // a path to the installed CLI
		pkg = path.Base(pkg)
	}
	if pkg == "skills" || strings.HasPrefix(pkg, "skills@") {
		if len(words) < 2 {
			return nil, InvalidError("the command has no `add` and no source")
		}
		switch words[1] {
		case "add", "a", "use":
			words = words[2:]
		default:
			return nil, InvalidError(fmt.Sprintf("only `skills add` can be pasted here, not `skills %s`", words[1]))
		}
	}
	a := &AddSource{Notes: []string{}}
	var source string
	ignored := []string{}
	// Variadic options take words until the next option or something that looks like a source.
	takeMany := func(ws []string, i *int, inline string, hasInline bool) []string {
		if hasInline {
			return []string{inline}
		}
		var out []string
		for *i+1 < len(ws) && !strings.HasPrefix(ws[*i+1], "-") && !strings.Contains(ws[*i+1], "/") {
			*i++
			out = append(out, ws[*i])
		}
		return out
	}
	for i := 0; i < len(words); i++ {
		w := words[i]
		if !strings.HasPrefix(w, "-") {
			if source == "" {
				source = w
			} else {
				a.Skills = append(a.Skills, w) // `skills add src name` is not valid CLI, but means the same
			}
			continue
		}
		f, v, inline := w, "", false
		if strings.HasPrefix(w, "--") {
			if ff, vv, ok := strings.Cut(w, "="); ok {
				f, v, inline = ff, vv, true
			}
		}
		switch f {
		case "-s", "--skill":
			for _, s := range takeMany(words, &i, v, inline) {
				if s == "*" {
					a.All = true
				} else if s != "" {
					a.Skills = append(a.Skills, s)
				}
			}
		case "--exclude":
			for _, s := range takeMany(words, &i, v, inline) {
				for _, p := range splitEscapedCommas(s) {
					if p != "" {
						a.Exclude = append(a.Exclude, p)
					}
				}
			}
		case "--all":
			a.All = true
		case "-a", "--agent":
			takeMany(words, &i, v, inline) // the hub assigns skills per device and harness instead
		case "--rename":
			if !inline && i+1 < len(words) {
				i++
			}
			a.Notes = append(a.Notes, "--rename was ignored: the skill keeps its own name.")
		case "-g", "--global", "-y", "--yes", "-l", "--list", "--copy", "-q", "--quiet", "--bypass-audit",
			"--gitignore", "--no-gitignore", "--no-config", "--full-depth":
		default:
			ignored = append(ignored, f)
		}
	}
	if len(ignored) > 0 {
		a.Notes = append(a.Notes, "Ignored options: "+strings.Join(ignored, ", ")+".")
	}
	if source == "" {
		return nil, InvalidError("the command has no source repository")
	}
	if err := a.setSource(source); err != nil {
		return nil, err
	}
	return a, nil
}

func stripLauncher(ws []string) []string {
	if len(ws) == 0 {
		return ws
	}
	n, ok := launchers[path.Base(ws[0])]
	if !ok {
		return ws
	}
	if n == 2 { // pnpm dlx, yarn dlx, bun x, npm exec
		if len(ws) < 2 || (ws[1] != "dlx" && ws[1] != "x" && ws[1] != "exec") {
			return ws
		}
	}
	ws = ws[n:]
	for len(ws) > 0 && (strings.HasPrefix(ws[0], "-")) {
		if ws[0] == "--" {
			return ws[1:]
		}
		if ws[0] == "-p" || ws[0] == "--package" { // npx -p skills skills add
			ws = ws[min(2, len(ws)):]
			continue
		}
		ws = ws[1:] // -y, --yes, --bun, ...
	}
	return ws
}

func splitEscapedCommas(s string) []string {
	var out []string
	var cur strings.Builder
	for i := 0; i < len(s); i++ {
		switch {
		case s[i] == '\\' && i+1 < len(s) && s[i+1] == ',':
			cur.WriteByte(',')
			i++
		case s[i] == ',':
			out = append(out, cur.String())
			cur.Reset()
		default:
			cur.WriteByte(s[i])
		}
	}
	return append(out, cur.String())
}

// setSource resolves a skills CLI source into a clone URL, ref and subpath.
func (a *AddSource) setSource(src string) error {
	src = strings.TrimSpace(src)
	switch {
	case strings.HasPrefix(src, "./") || strings.HasPrefix(src, "../") || strings.HasPrefix(src, "/") || strings.HasPrefix(src, "~"):
		return InvalidError("local paths can't be imported from the hub; push the skills to a git repository or upload an archive")
	case scpLike.MatchString(src) && !strings.Contains(src, "://"):
		m := scpLike.FindStringSubmatch(src)
		a.URL = "https://" + m[1] + "/" + strings.TrimPrefix(m[2], "/")
		a.Notes = append(a.Notes, "SSH URLs aren't supported, so the repository is cloned over HTTPS. Add an access token if it's private.")
		return nil
	case strings.HasPrefix(strings.ToLower(src), "ssh://"):
		u, err := url.Parse(src)
		if err != nil {
			return InvalidError("invalid ssh url")
		}
		a.URL = "https://" + u.Hostname() + u.Path
		a.Notes = append(a.Notes, "SSH URLs aren't supported, so the repository is cloned over HTTPS. Add an access token if it's private.")
		return nil
	}
	if !strings.Contains(src, "://") {
		repo, at, hasAt := strings.Cut(src, "@")
		if ownerRepo.MatchString(repo) {
			a.URL = "https://github.com/" + strings.TrimSuffix(repo, ".git")
			if hasAt && at != "" {
				a.atSuffix(at)
			}
			return nil
		}
		if strings.Contains(src, ".") && !strings.Contains(src, " ") {
			src = "https://" + src // github.com/o/r, skills.sh/o/r/s
		} else {
			return InvalidError(fmt.Sprintf("%q is not a repository: use owner/repo or a URL", src))
		}
	}
	if strings.HasPrefix(strings.ToLower(src), "file://") { // same as the Git tab accepts
		a.URL = src
		return nil
	}
	u, err := url.Parse(src)
	if err != nil || u.Host == "" {
		return InvalidError("invalid source url")
	}
	if u.Scheme != "https" && u.Scheme != "http" {
		return InvalidError("unsupported source url: use https://")
	}
	if u.Fragment != "" {
		return InvalidError("well-known skill endpoints (#@skill) aren't supported; use the git repository URL")
	}
	host := strings.ToLower(u.Hostname())
	segs := strings.FieldsFunc(u.Path, func(r rune) bool { return r == '/' })
	switch {
	case host == "skills.sh" || host == "www.skills.sh":
		// skills.sh/<owner>/<repo>[/<skill>]
		if len(segs) < 2 {
			return InvalidError("this skills.sh link doesn't point at a repository; open a skill and copy its install command")
		}
		a.URL = "https://github.com/" + segs[0] + "/" + segs[1]
		if len(segs) >= 3 {
			a.Skills = append(a.Skills, segs[2])
		}
		return nil
	case host == "github.com" || host == "www.github.com":
		if len(segs) < 2 {
			return InvalidError("the GitHub URL has no repository")
		}
		a.URL = "https://github.com/" + segs[0] + "/" + strings.TrimSuffix(segs[1], ".git")
		if len(segs) >= 4 && (segs[2] == "tree" || segs[2] == "blob") {
			a.Ref = segs[3]
			a.setSubpath(segs[4:], segs[2] == "blob")
		}
		return nil
	case strings.Contains(u.Path, "/_git/"):
		q := u.Query()
		if p := strings.Trim(q.Get("path"), "/"); p != "" {
			a.setSubpath(strings.Split(p, "/"), false)
		}
		if v := q.Get("version"); strings.HasPrefix(v, "GB") {
			a.Ref = strings.TrimPrefix(v, "GB")
		}
		u.RawQuery = ""
		a.URL = u.String()
		return nil
	}
	// GitLab and other hosts: <repo>/-/tree/<ref>/<path>
	if i := indexOf(segs, "-"); i > 0 && i+2 < len(segs) && (segs[i+1] == "tree" || segs[i+1] == "blob") {
		a.Ref = segs[i+2]
		a.setSubpath(segs[i+3:], segs[i+1] == "blob")
		segs = segs[:i]
	}
	u.Path = "/" + strings.Join(segs, "/")
	u.RawQuery, u.Fragment = "", ""
	a.URL = u.String()
	return nil
}

func (a *AddSource) setSubpath(segs []string, blob bool) {
	if blob && len(segs) > 0 && strings.EqualFold(segs[len(segs)-1], "SKILL.md") {
		segs = segs[:len(segs)-1]
	}
	if len(segs) > 0 {
		a.Subpath = strings.Join(segs, "/")
	}
}

// atSuffix reads owner/repo@x: a tag or commit when it looks like one (or a
// --skill names the skill already), else a skill name.
func (a *AddSource) atSuffix(at string) {
	if len(a.Skills) > 0 || a.All || refLike.MatchString(at) {
		a.Ref = at
		return
	}
	a.Skills = append(a.Skills, at)
}

func indexOf(ss []string, s string) int {
	for i, x := range ss {
		if x == s {
			return i
		}
	}
	return -1
}

// Select picks the found skills the source asks for. explicit reports that the
// command named its skills (subpath, --skill, @skill, --all), so the import
// can run without asking; unmatched lists patterns that matched nothing.
func (a *AddSource) Select(found []Found) (selected []string, explicit bool, unmatched []string) {
	match := func(pattern string, f Found) bool {
		p := strings.ToLower(pattern)
		for _, cand := range []string{strings.ToLower(f.Name), path.Base(f.Path), slugify(f.Name)} {
			if ok, _ := path.Match(p, cand); ok {
				return true
			}
			if ok, _ := path.Match(slugify(p), cand); ok && !strings.ContainsAny(p, "*?[") {
				return true
			}
		}
		return false
	}
	in := func(f Found) bool {
		switch {
		case a.Subpath != "":
			if f.Path != a.Subpath && !strings.HasPrefix(f.Path, a.Subpath+"/") {
				return false
			}
			if len(a.Skills) == 0 {
				return true
			}
		case a.All:
			return true
		case len(a.Skills) == 0:
			return true // no choice in the command: offer everything
		}
		for _, p := range a.Skills {
			if match(p, f) {
				return true
			}
		}
		return a.All
	}
	selected = []string{}
	for _, f := range found {
		if !in(f) {
			continue
		}
		excluded := false
		for _, x := range a.Exclude {
			if match(x, f) {
				excluded = true
				break
			}
		}
		if !excluded {
			selected = append(selected, f.Path)
		}
	}
	for _, p := range a.Skills {
		hit := false
		for _, f := range found {
			if match(p, f) {
				hit = true
				break
			}
		}
		if !hit {
			unmatched = append(unmatched, p)
		}
	}
	explicit = a.Subpath != "" || a.All || len(a.Skills) > 0
	return selected, explicit, unmatched
}
