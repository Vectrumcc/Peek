package skills

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"path/filepath"
	"sort"
	"sync"
	"time"

	"github.com/johannSo/Peek/internal/server/activity"
	"github.com/johannSo/Peek/internal/server/assign"
	"github.com/johannSo/Peek/internal/server/deps"
	"github.com/johannSo/Peek/internal/server/store"

	"github.com/johannSo/Peek/internal/skillpack"
)

var (
	ErrNotFound = errors.New("skill not found")
	ErrExists   = errors.New("skill name already exists")
	ErrReadOnly = errors.New("git skills are read-only")
	ErrNotGit   = errors.New("skill is not a git skill")
	// ErrNoVersion: the skill never had a version with this hash.
	ErrNoVersion = errors.New("version not found")
)

// InvalidError marks a client mistake (maps to HTTP 400).
type InvalidError string

func (e InvalidError) Error() string { return string(e) }

// Source types.
const (
	SourceUpload = "upload"
	SourceInline = "inline"
	SourceGit    = "git"
)

// Service owns skill rows, versions and blobs. It is stateless apart from
// its deps, so every consumer may construct its own with NewService.
type Service struct {
	d     *deps.Deps
	Blobs Blobs
}

func NewService(d *deps.Deps) *Service {
	return &Service{d: d, Blobs: Blobs{Dir: filepath.Join(d.Cfg.DataDir, "skills")}}
}

// FileInfo is one entry of skill_versions.files.
type FileInfo struct {
	Path string `json:"path"`
	Size int    `json:"size"`
	Mode int    `json:"mode"`
}

// Skill is the JSON shape of a skill.
type Skill struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	Description string `json:"description"`
	SourceType  string `json:"sourceType"`
	GitURL      string `json:"gitUrl"` // never contains credentials
	// HasCredentials: sealed git credentials are stored for the remote.
	HasCredentials bool   `json:"hasCredentials"`
	GitRef         string `json:"gitRef"`
	GitSubpath     string `json:"gitSubpath"`
	CurrentHash    string `json:"currentHash"`
	LastCheckedAt  int64  `json:"lastCheckedAt"`
	LastError      string `json:"lastError"`
	UpdatedAt      int64  `json:"updatedAt"`
	UsedOn         int    `json:"usedOn"`
}

// Version is one stored version of a skill.
type Version struct {
	Hash      string `json:"hash"`
	Size      int64  `json:"size"`
	CreatedAt int64  `json:"createdAt"`
}

const skillSelect = `SELECT id, name, description, source_type, COALESCE(git_url,''), git_auth_enc<>'', COALESCE(git_ref,''),
 COALESCE(git_subpath,''), COALESCE(current_hash,''), COALESCE(last_checked_at,0), COALESCE(last_error,''), updated_at FROM skills`

type rowScanner interface{ Scan(...any) error }

func scanSkill(r rowScanner) (*Skill, error) {
	var s Skill
	err := r.Scan(&s.ID, &s.Name, &s.Description, &s.SourceType, &s.GitURL, &s.HasCredentials, &s.GitRef, &s.GitSubpath,
		&s.CurrentHash, &s.LastCheckedAt, &s.LastError, &s.UpdatedAt)
	return &s, err
}

func (s *Service) usedOn(ctx context.Context, id string) int {
	devs, err := assign.DevicesWithItem(ctx, s.d.DB, "skill", id)
	if err != nil {
		return 0
	}
	return len(devs)
}

// Get returns one skill including usedOn.
func (s *Service) Get(ctx context.Context, id string) (*Skill, error) {
	sk, err := scanSkill(s.d.DB.SQL.QueryRowContext(ctx, skillSelect+` WHERE id=?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	sk.UsedOn = s.usedOn(ctx, id)
	return sk, nil
}

// List returns all skills ordered by name.
func (s *Service) List(ctx context.Context) ([]*Skill, error) {
	rows, err := s.d.DB.SQL.QueryContext(ctx, skillSelect+` ORDER BY name`)
	if err != nil {
		return nil, err
	}
	out := []*Skill{}
	for rows.Next() {
		sk, err := scanSkill(rows)
		if err != nil {
			rows.Close()
			return nil, err
		}
		out = append(out, sk)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	for _, sk := range out {
		sk.UsedOn = s.usedOn(ctx, sk.ID)
	}
	return out, nil
}

// CreateParams describes a new skill row; the first version is saved by Create.
type CreateParams struct {
	Name, SourceType       string
	GitURL, GitRef, GitSub string
	GitAuthEnc             string // sealed GitAuth JSON, "" for none
	// LenientName skips the SKILL.md name == skill name check (git imports
	// may fall back to the folder name); SKILL.md must still exist.
	LenientName bool
}

// Create inserts a skill row and saves its first version. Name must be a
// valid slug and match the SKILL.md frontmatter.
func (s *Service) Create(ctx context.Context, p CreateParams, files map[string]File) (*Skill, error) {
	if !ValidName(p.Name) {
		return nil, InvalidError("invalid skill name")
	}
	if p.LenientName {
		if _, ok := files["SKILL.md"]; !ok {
			return nil, InvalidError("SKILL.md is required at the root")
		}
	} else if err := checkSkillMD(files, p.Name); err != nil {
		return nil, err
	}
	id := store.NewID()
	now := time.Now().UnixMilli()
	_, err := s.d.DB.SQL.ExecContext(ctx, `INSERT INTO skills(id,name,description,source_type,git_url,git_ref,git_subpath,git_auth_enc,created_at,updated_at)
VALUES(?,?,?,?,NULLIF(?,''),NULLIF(?,''),NULLIF(?,''),?,?,?)`,
		id, p.Name, "", p.SourceType, p.GitURL, p.GitRef, p.GitSub, p.GitAuthEnc, now, now)
	if err != nil {
		if store.IsUnique(err) {
			return nil, ErrExists
		}
		return nil, err
	}
	if _, _, err := s.SaveVersion(ctx, id, files); err != nil {
		s.d.DB.SQL.ExecContext(ctx, `DELETE FROM skills WHERE id=?`, id)
		s.Blobs.DeleteSkill(id)
		return nil, err
	}
	s.d.Activity.Add(ctx, activity.KindSkill, p.Name, "Skill created ("+p.SourceType+")", map[string]any{"skillId": id})
	return s.Get(ctx, id)
}

func checkSkillMD(files map[string]File, wantName string) error {
	md, ok := files["SKILL.md"]
	if !ok {
		return InvalidError("SKILL.md is required at the root")
	}
	name, _, err := ParseFrontmatter(md.Data)
	if err != nil {
		return InvalidError(err.Error())
	}
	if wantName != "" && name != wantName {
		return InvalidError("SKILL.md name \"" + name + "\" does not match skill name \"" + wantName + "\"")
	}
	return nil
}

func fileInfos(files map[string]File) []FileInfo {
	out := make([]FileInfo, 0, len(files))
	for p, f := range files {
		mode := 0o644
		if f.Executable() {
			mode = 0o755
		}
		out = append(out, FileInfo{Path: p, Size: len(f.Data), Mode: mode})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Path < out[j].Path })
	return out
}

// skillLocks serializes read-modify-write cycles per skill. It is global
// because every consumer may construct its own Service.
var skillLocks sync.Map // skill id -> *sync.Mutex

// lockSkill blocks until the skill's lock is free and returns its unlock.
func lockSkill(id string) (unlock func()) {
	m, _ := skillLocks.LoadOrStore(id, new(sync.Mutex))
	mu := m.(*sync.Mutex)
	mu.Lock()
	return mu.Unlock
}

// SaveVersion packs files, stores the blob and version row, makes it the
// current version and notifies devices that have the skill assigned. changed
// is false when the content equals the current version. Concurrent saves of
// one skill run one after the other, so only one of two identical saves
// reports a change.
func (s *Service) SaveVersion(ctx context.Context, skillID string, files map[string]File) (hash string, changed bool, err error) {
	defer lockSkill(skillID)()
	return s.saveVersion(ctx, skillID, files)
}

// saveVersion is SaveVersion for callers that already hold the skill's lock.
func (s *Service) saveVersion(ctx context.Context, skillID string, files map[string]File) (hash string, changed bool, err error) {
	var cur sql.NullString
	err = s.d.DB.SQL.QueryRowContext(ctx, `SELECT current_hash FROM skills WHERE id=?`, skillID).Scan(&cur)
	if errors.Is(err, sql.ErrNoRows) {
		return "", false, ErrNotFound
	}
	if err != nil {
		return "", false, err
	}
	data, hash, err := skillpack.Pack(files)
	if err != nil {
		return "", false, err
	}
	if cur.Valid && cur.String == hash {
		return hash, false, nil
	}
	desc := ""
	if md, ok := files["SKILL.md"]; ok {
		if _, d, err := ParseFrontmatter(md.Data); err == nil {
			desc = d
		}
	}
	if err := s.Blobs.Put(skillID, hash, data); err != nil {
		return "", false, err
	}
	infos, _ := json.Marshal(fileInfos(files))
	now := time.Now().UnixMilli()
	tx, err := s.d.DB.SQL.BeginTx(ctx, nil)
	if err != nil {
		return "", false, err
	}
	defer tx.Rollback()
	// Going back to an older content hash makes it the newest version again.
	if _, err := tx.ExecContext(ctx, `INSERT INTO skill_versions(skill_id,hash,size,files,created_at) VALUES(?,?,?,?,?)
ON CONFLICT(skill_id,hash) DO UPDATE SET created_at=excluded.created_at`,
		skillID, hash, len(data), string(infos), now); err != nil {
		return "", false, err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE skills SET current_hash=?, description=?, updated_at=? WHERE id=?`,
		hash, desc, now, skillID); err != nil {
		return "", false, err
	}
	if err := tx.Commit(); err != nil {
		return "", false, err
	}
	assign.NotifyItem(ctx, s.d, "skill", skillID)
	return hash, true, nil
}

// CurrentFiles unpacks the current version.
func (s *Service) CurrentFiles(ctx context.Context, sk *Skill) (map[string]File, error) {
	if sk.CurrentHash == "" {
		return map[string]File{}, nil
	}
	data, err := s.Blobs.Get(sk.ID, sk.CurrentHash)
	if err != nil {
		return nil, err
	}
	return skillpack.Unpack(data)
}

// At returns sk as it was at a stored version: CurrentFiles and FileList of
// the result read that version. An empty hash means the current one.
func (s *Service) At(ctx context.Context, sk *Skill, hash string) (*Skill, error) {
	if hash == "" || hash == sk.CurrentHash {
		return sk, nil
	}
	var n int
	if err := s.d.DB.SQL.QueryRowContext(ctx, `SELECT COUNT(*) FROM skill_versions WHERE skill_id=? AND hash=?`, sk.ID, hash).Scan(&n); err != nil {
		return nil, err
	}
	if n == 0 {
		return nil, ErrNoVersion
	}
	old := *sk
	old.CurrentHash = hash
	return &old, nil
}

// FileList returns the stored file list of the current version.
func (s *Service) FileList(ctx context.Context, sk *Skill) ([]FileInfo, error) {
	var raw string
	err := s.d.DB.SQL.QueryRowContext(ctx, `SELECT files FROM skill_versions WHERE skill_id=? AND hash=?`, sk.ID, sk.CurrentHash).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return []FileInfo{}, nil
	}
	if err != nil {
		return nil, err
	}
	out := []FileInfo{}
	if err := json.Unmarshal([]byte(raw), &out); err != nil {
		return nil, err
	}
	return out, nil
}

// Versions lists stored versions, newest first.
func (s *Service) Versions(ctx context.Context, id string) ([]Version, error) {
	rows, err := s.d.DB.SQL.QueryContext(ctx, `SELECT hash,size,created_at FROM skill_versions WHERE skill_id=? ORDER BY created_at DESC, rowid DESC`, id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Version{}
	for rows.Next() {
		var v Version
		if err := rows.Scan(&v.Hash, &v.Size, &v.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, rows.Err()
}

// Delete removes the skill, its assignments, versions and blobs. The devices
// that have it are collected while the assignment rows still identify them,
// and notified after the commit (so they never re-fetch the old state).
func (s *Service) Delete(ctx context.Context, id string) error {
	sk, err := s.Get(ctx, id)
	if err != nil {
		return err
	}
	devs, err := assign.DevicesWithItem(ctx, s.d.DB, "skill", id)
	if err != nil {
		return err
	}
	tx, err := s.d.DB.SQL.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, q := range []string{
		`DELETE FROM assignments WHERE item_kind='skill' AND item_id=?`,
		`DELETE FROM skill_versions WHERE skill_id=?`,
		`DELETE FROM skills WHERE id=?`,
	} {
		if _, err := tx.ExecContext(ctx, q, id); err != nil {
			return err
		}
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	for _, dev := range devs {
		s.d.Events.Notify(dev)
	}
	s.Blobs.DeleteSkill(id)
	s.d.Activity.Add(ctx, activity.KindSkill, sk.Name, "Skill deleted", map[string]any{"skillId": id})
	return nil
}
