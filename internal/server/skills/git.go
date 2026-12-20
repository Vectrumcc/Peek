package skills

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"net/url"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/johannSo/ai-head/internal/skillpack"
)

// CloneTimeout bounds one git clone.
const CloneTimeout = 2 * time.Minute

// Found is a skill directory discovered in a repository. Path is relative to
// the repo root ("." when SKILL.md is at the root).
type Found struct {
	Path        string `json:"path"`
	Name        string `json:"name"`
	Description string `json:"description"`
}

// GitError is a failure talking to the git remote (maps to HTTP 502).
type GitError string

func (e GitError) Error() string { return string(e) }

func validateGitSource(rawURL, ref string) error {
	u := strings.TrimSpace(rawURL)
	low := strings.ToLower(u)
	switch {
	case u == "":
		return InvalidError("git url is required")
	case strings.HasPrefix(low, "https://"), strings.HasPrefix(low, "http://"), strings.HasPrefix(low, "file://"):
	case strings.HasPrefix(u, "git@") || strings.HasPrefix(low, "ssh://"):
		return InvalidError("ssh git urls are not supported; use an https:// url")
	default:
		return InvalidError("unsupported git url: use https://, http:// or file://")
	}
	if pu, err := url.Parse(u); err != nil || pu.Path == "" && pu.Host == "" {
		return InvalidError("invalid git url")
	}
	if strings.HasPrefix(ref, "-") || strings.ContainsAny(ref, " \t\r\n\x00") {
		return InvalidError("invalid git ref")
	}
	return nil
}

// validate refuses credentials the git credential protocol cannot carry: a
// line break would end the value early and let the rest inject further
// protocol lines.
func (a *GitAuth) validate() error {
	if a != nil && strings.ContainsAny(a.Username+a.Password, "\r\n") {
		return InvalidError("token contains a line break")
	}
	return nil
}

// GitAuth holds basic-auth credentials for an http(s) git remote. They are
// stored sealed, never inside the URL.
type GitAuth struct {
	Username string `json:"username"`
	Password string `json:"password"`
}

// defaultTokenUser is the username sent with a bare access token; GitHub,
// GitLab and Gitea accept any non-empty username with a token.
const defaultTokenUser = "x-access-token"

// SplitGitURL removes userinfo from rawURL and returns it as credentials. A
// non-empty token replaces the password (keeping a username from the URL).
func SplitGitURL(rawURL, token string) (clean string, auth *GitAuth, err error) {
	clean = strings.TrimSpace(rawURL)
	token = strings.TrimSpace(token)
	u, perr := url.Parse(clean)
	if perr != nil || u.User == nil {
		if token != "" {
			if perr != nil {
				return "", nil, InvalidError("invalid git url")
			}
			auth = &GitAuth{Username: defaultTokenUser, Password: token}
			if err := auth.validate(); err != nil {
				return "", nil, err
			}
		}
		return clean, auth, nil
	}
	pw, _ := u.User.Password()
	auth = &GitAuth{Username: u.User.Username(), Password: pw}
	if token != "" {
		auth.Password = token
	}
	if auth.Username == "" {
		auth.Username = defaultTokenUser
	}
	if auth.Password == "" && !strings.Contains(u.User.String(), ":") {
		// https://token@host/repo: the single userinfo part is the secret.
		auth = &GitAuth{Username: defaultTokenUser, Password: u.User.Username()}
	}
	if err := auth.validate(); err != nil {
		return "", nil, err
	}
	u.User = nil
	return u.String(), auth, nil
}

// gitAuthEnv makes git answer credential requests for rawURL's scheme and
// host only, with values passed through the environment (never argv, so
// they do not show up in process listings or error messages).
func gitAuthEnv(rawURL string, auth *GitAuth) []string {
	if auth == nil {
		return nil
	}
	u, err := url.Parse(rawURL)
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") {
		return nil
	}
	helper := `!f() { test "$1" = get || exit 0; printf 'username=%s\npassword=%s\n' "$AIHEAD_GIT_USERNAME" "$AIHEAD_GIT_PASSWORD"; }; f`
	return []string{
		"GIT_CONFIG_COUNT=2",
		"GIT_CONFIG_KEY_0=credential.helper", "GIT_CONFIG_VALUE_0=", // drop any configured helpers
		"GIT_CONFIG_KEY_1=credential." + u.Scheme + "://" + u.Host + ".helper", "GIT_CONFIG_VALUE_1=" + helper,
		"AIHEAD_GIT_USERNAME=" + auth.Username, "AIHEAD_GIT_PASSWORD=" + auth.Password,
	}
}

// cloneRepo shallow-clones into a fresh temp dir; the caller must call
// cleanup. rawURL must not carry credentials; auth (may be nil) supplies them.
func cloneRepo(ctx context.Context, rawURL, ref string, auth *GitAuth) (dir string, cleanup func(), err error) {
	rawURL = strings.TrimSpace(rawURL)
	if err := validateGitSource(rawURL, ref); err != nil {
		return "", nil, err
	}
	if err := auth.validate(); err != nil { // stored credentials too, not only fresh input
		return "", nil, err
	}
	tmp, err := os.MkdirTemp("", "aihead-git-*")
	if err != nil {
		return "", nil, err
	}
	cleanup = func() { os.RemoveAll(tmp) }
	cctx, cancel := context.WithTimeout(ctx, CloneTimeout)
	defer cancel()
	args := []string{"clone", "--depth", "1", "--no-tags", "--quiet"}
	if ref != "" {
		args = append(args, "--branch", ref)
	}
	repo := filepath.Join(tmp, "repo")
	args = append(args, "--", rawURL, repo)
	cmd := exec.CommandContext(cctx, "git", args...)
	cmd.Env = append(os.Environ(), "GIT_TERMINAL_PROMPT=0", "GIT_ASKPASS=/bin/true",
		"GIT_ALLOW_PROTOCOL=https:http:file", "LC_ALL=C")
	cmd.Env = append(cmd.Env, gitAuthEnv(rawURL, auth)...)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		cleanup()
		if cctx.Err() == context.DeadlineExceeded {
			return "", nil, GitError("git clone timed out")
		}
		if ctx.Err() != nil {
			return "", nil, ctx.Err()
		}
		var pe *exec.Error
		if errors.As(err, &pe) {
			return "", nil, fmt.Errorf("git is not available: %w", err)
		}
		msg := strings.ReplaceAll(stderr.String(), rawURL, "<url>")
		if auth != nil && auth.Password != "" {
			msg = strings.ReplaceAll(msg, auth.Password, "<redacted>")
		}
		msg = strings.TrimSpace(msg)
		if i := strings.LastIndex(msg, "\n"); i >= 0 {
			msg = strings.TrimSpace(msg[i+1:])
		}
		if msg == "" {
			msg = err.Error()
		}
		return "", nil, GitError("git clone failed: " + msg)
	}
	return repo, cleanup, nil
}

var nonSlug = regexp.MustCompile(`[^a-z0-9]+`)

func slugify(s string) string {
	s = strings.Trim(nonSlug.ReplaceAllString(strings.ToLower(s), "-"), "-")
	if len(s) > 48 {
		s = strings.Trim(s[:48], "-")
	}
	return s
}

// folderName is the directory name a skill at relPath falls back to; the
// repository's name for a skill at the repo root, never ".".
func folderName(relPath, repoURL string) string {
	if relPath != "." && relPath != "" {
		return path.Base(relPath)
	}
	base := path.Base(strings.TrimSuffix(strings.TrimRight(repoURL, "/"), ".git"))
	if base == "." || base == "/" || base == "" {
		return "skill"
	}
	return base
}

// skillIdentity derives name and description from a skill directory's SKILL.md.
// The frontmatter name wins when it is a valid slug; a missing or invalid name
// falls back to the slugified folder name. Unreadable frontmatter is an error.
func skillIdentity(relPath string, skillMD []byte, repoURL string) (name, desc string, err error) {
	name, desc, perr := ParseFrontmatter(skillMD)
	if perr == nil {
		return name, desc, nil
	}
	if _, _, serr := splitFrontmatter(skillMD); serr != nil {
		return "", "", serr
	}
	folder := folderName(relPath, repoURL)
	name = slugify(folder)
	if !ValidName(name) {
		return "", "", fmt.Errorf("%v and folder name %q is not a valid skill name", perr, folder)
	}
	return name, "", nil
}

// Scan shallow-clones rawURL (at ref, or the default branch) and lists the
// directories holding a SKILL.md. Credentials may be inside rawURL or given
// as token; they are only used for the clone.
func Scan(ctx context.Context, rawURL, ref, token string) ([]Found, error) {
	url, auth, err := SplitGitURL(rawURL, token)
	if err != nil {
		return nil, err
	}
	dir, cleanup, err := cloneRepo(ctx, url, ref, auth)
	if err != nil {
		return nil, err
	}
	defer cleanup()
	return scanDir(dir, url)
}

func scanDir(root, repoURL string) ([]Found, error) {
	out := []Found{}
	err := filepath.WalkDir(root, func(p string, de fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !de.IsDir() {
			return nil
		}
		if de.Name() == ".git" || de.Name() == "node_modules" {
			return filepath.SkipDir
		}
		md, err := os.ReadFile(filepath.Join(p, "SKILL.md"))
		if err != nil {
			return nil
		}
		rel, _ := filepath.Rel(root, p)
		rel = filepath.ToSlash(rel)
		name, desc, ierr := skillIdentity(rel, md, repoURL)
		if ierr != nil {
			name = folderName(rel, repoURL)
		}
		out = append(out, Found{Path: rel, Name: name, Description: desc})
		return filepath.SkipDir // nested skills inside a skill belong to it
	})
	sort.Slice(out, func(i, j int) bool { return out[i].Path < out[j].Path })
	return out, err
}

// collectFiles reads everything under root/rel (no .git, no symlinks) with the
// same limits as Unpack.
func collectFiles(root, rel string) (map[string]File, error) {
	base := filepath.Join(root, filepath.FromSlash(rel))
	if realBase, err := filepath.EvalSymlinks(base); err != nil {
		return nil, err
	} else if realRoot, err := filepath.EvalSymlinks(root); err != nil {
		return nil, err
	} else if r, err := filepath.Rel(realRoot, realBase); err != nil || r == ".." || strings.HasPrefix(r, "../") {
		return nil, errors.New("path escapes the repository")
	}
	files := map[string]File{}
	var lim skillpack.Limiter
	err := filepath.WalkDir(base, func(p string, de fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if de.IsDir() {
			if de.Name() == ".git" {
				return filepath.SkipDir
			}
			return nil
		}
		if !de.Type().IsRegular() { // skips symlinks, sockets, ...
			return nil
		}
		info, err := de.Info()
		if err != nil {
			return err
		}
		if err := lim.Add(info.Size()); err != nil {
			return err
		}
		data, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		r, _ := filepath.Rel(base, p)
		name, err := skillpack.CleanPath(filepath.ToSlash(r))
		if err != nil {
			return err
		}
		files[name] = File{Data: data, Mode: info.Mode() & 0o111}
		return nil
	})
	return files, err
}

// cleanSubpath normalises an import/refresh path; "." is the repo root.
func cleanSubpath(p string) (string, error) {
	p = strings.TrimSpace(strings.ReplaceAll(p, "\\", "/"))
	if p == "" || p == "." || p == "./" {
		return ".", nil
	}
	return skillpack.CleanPath(strings.TrimSuffix(p, "/"))
}
