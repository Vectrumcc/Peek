package skills

import (
	"context"
	"database/sql"
	"errors"
	"io/fs"
	"log"
	"strconv"
	"time"

	"github.com/johannSo/ai-head/internal/server/activity"
	"github.com/johannSo/ai-head/internal/server/deps"
)

const (
	defaultPollMinutes = 60
	firstPassDelay     = time.Minute
)

// Skipped describes a path that was not imported.
type Skipped struct {
	Path   string `json:"path"`
	Reason string `json:"reason"`
}

// ImportGit clones url once and creates one git skill per path.
func (s *Service) ImportGit(ctx context.Context, url, ref string, paths []string) (created []*Skill, skipped []Skipped, err error) {
	if len(paths) == 0 {
		return nil, nil, InvalidError("no paths given")
	}
	dir, cleanup, err := cloneRepo(ctx, url, ref)
	if err != nil {
		return nil, nil, err
	}
	defer cleanup()
	created, skipped = []*Skill{}, []Skipped{}
	seen := map[string]bool{}
	for _, raw := range paths {
		rel, err := cleanSubpath(raw)
		if err != nil {
			skipped = append(skipped, Skipped{raw, err.Error()})
			continue
		}
		if seen[rel] {
			continue
		}
		seen[rel] = true
		files, err := collectFiles(dir, rel)
		if err != nil || len(files) == 0 {
			reason := "path not found"
			if err != nil && !errors.Is(err, fs.ErrNotExist) {
				reason = err.Error()
			}
			skipped = append(skipped, Skipped{rel, reason})
			continue
		}
		md, ok := files["SKILL.md"]
		if !ok {
			skipped = append(skipped, Skipped{rel, "no SKILL.md in this folder"})
			continue
		}
		name, _, err := skillIdentity(rel, md.Data, url)
		if err != nil {
			skipped = append(skipped, Skipped{rel, err.Error()})
			continue
		}
		sk, err := s.Create(ctx, CreateParams{Name: name, SourceType: SourceGit, GitURL: url, GitRef: ref, GitSub: rel, LenientName: true}, files)
		switch {
		case errors.Is(err, ErrExists):
			skipped = append(skipped, Skipped{rel, "name exists"})
		case err != nil:
			skipped = append(skipped, Skipped{rel, err.Error()})
		default:
			created = append(created, sk)
		}
	}
	return created, skipped, nil
}

// RefreshGroup clones (url, ref) once and refreshes every git skill that uses
// it. It returns the clone error, if any; per-skill outcomes are stored in
// skills.last_checked_at / last_error.
func (s *Service) RefreshGroup(ctx context.Context, url, ref string) error {
	rows, err := s.d.DB.SQL.QueryContext(ctx, `SELECT id FROM skills WHERE source_type='git' AND git_url=? AND COALESCE(git_ref,'')=?`, url, ref)
	if err != nil {
		return err
	}
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return err
		}
		ids = append(ids, id)
	}
	rows.Close()
	if len(ids) == 0 {
		return nil
	}
	dir, cleanup, cerr := cloneRepo(ctx, url, ref)
	if cerr != nil {
		for _, id := range ids {
			s.markChecked(ctx, id, cerr.Error())
		}
		return cerr
	}
	defer cleanup()
	for _, id := range ids {
		s.refreshFrom(ctx, dir, id)
	}
	return nil
}

func (s *Service) refreshFrom(ctx context.Context, repoDir, id string) {
	sk, err := s.Get(ctx, id)
	if err != nil {
		return
	}
	files, err := collectFiles(repoDir, sk.GitSubpath)
	if err != nil || len(files) == 0 {
		msg := "skill folder no longer exists in the repository"
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			msg = err.Error()
		}
		s.markChecked(ctx, id, msg)
		return
	}
	if _, ok := files["SKILL.md"]; !ok {
		s.markChecked(ctx, id, "SKILL.md no longer exists in the repository")
		return
	}
	_, changed, err := s.SaveVersion(ctx, id, files)
	if err != nil {
		s.markChecked(ctx, id, err.Error())
		return
	}
	s.markChecked(ctx, id, "")
	if changed {
		s.d.Activity.Add(ctx, activity.KindSkill, sk.Name, "Skill updated from git", map[string]any{"skillId": id})
	}
}

func (s *Service) markChecked(ctx context.Context, id, errMsg string) {
	s.d.DB.SQL.ExecContext(ctx, `UPDATE skills SET last_checked_at=?, last_error=? WHERE id=?`,
		time.Now().UnixMilli(), errMsg, id)
}

// RefreshSkill refreshes the (url, ref) group of one git skill. The skill's
// own outcome is in the returned Skill (lastError); a clone failure is also
// returned as an error.
func (s *Service) RefreshSkill(ctx context.Context, id string) (*Skill, error) {
	sk, err := s.Get(ctx, id)
	if err != nil {
		return nil, err
	}
	if sk.SourceType != SourceGit {
		return nil, ErrNotGit
	}
	rerr := s.RefreshGroup(ctx, sk.GitURL, sk.GitRef)
	out, err := s.Get(ctx, id)
	if err != nil {
		return nil, err
	}
	return out, rerr
}

// PollMinutes reads settings.git_poll_minutes (default 60).
func (s *Service) PollMinutes(ctx context.Context) int {
	var v string
	err := s.d.DB.SQL.QueryRowContext(ctx, `SELECT value FROM settings WHERE key='git_poll_minutes'`).Scan(&v)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return defaultPollMinutes
	}
	n, err := strconv.Atoi(v)
	if err != nil || n < 1 {
		return defaultPollMinutes
	}
	return n
}

// RefreshAll refreshes every distinct (url, ref) group once.
func (s *Service) RefreshAll(ctx context.Context) {
	rows, err := s.d.DB.SQL.QueryContext(ctx, `SELECT DISTINCT git_url, COALESCE(git_ref,'') FROM skills WHERE source_type='git' AND git_url IS NOT NULL`)
	if err != nil {
		return
	}
	type group struct{ url, ref string }
	var groups []group
	for rows.Next() {
		var g group
		if rows.Scan(&g.url, &g.ref) == nil {
			groups = append(groups, g)
		}
	}
	rows.Close()
	for _, g := range groups {
		if ctx.Err() != nil {
			return
		}
		if err := s.RefreshGroup(ctx, g.url, g.ref); err != nil && ctx.Err() == nil {
			log.Printf("skills: git refresh %s: %v", g.url, err)
		}
	}
}

// Refresher periodically refreshes git skills.
type Refresher struct {
	s          *Service
	FirstDelay time.Duration
}

func NewRefresher(d *deps.Deps) *Refresher {
	return &Refresher{s: NewService(d), FirstDelay: firstPassDelay}
}

// Run blocks until ctx is done. The first pass runs after FirstDelay, later
// passes every settings.git_poll_minutes (re-read each cycle).
func (r *Refresher) Run(ctx context.Context) {
	wait := r.FirstDelay
	for {
		t := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			t.Stop()
			return
		case <-t.C:
		}
		r.s.RefreshAll(ctx)
		wait = time.Duration(r.s.PollMinutes(ctx)) * time.Minute
	}
}
