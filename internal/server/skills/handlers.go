package skills

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"unicode/utf8"

	"github.com/go-chi/chi/v5"

	"github.com/johannSo/Peek/internal/server/activity"
	"github.com/johannSo/Peek/internal/server/deps"
	"github.com/johannSo/Peek/internal/server/httpx"

	"github.com/johannSo/Peek/internal/skillpack"
)

const maxUpload = 20 << 20

type handler struct {
	d *deps.Deps
	s *Service
}

// Mount registers the skill routes; mount behind RequireSession + CSRF.
func Mount(r chi.Router, d *deps.Deps) *Service {
	h := handler{d: d, s: NewService(d)}
	r.Get("/api/skills", h.list)
	r.Post("/api/skills", h.create)
	r.Post("/api/skills/git/scan", h.gitScan)
	r.Post("/api/skills/git/resolve", h.gitResolve)
	r.Post("/api/skills/git/import", h.gitImport)
	r.Post("/api/skills/{id}/refresh", h.refresh)
	r.Get("/api/skills/{id}", h.get)
	r.Patch("/api/skills/{id}", h.patch)
	r.Delete("/api/skills/{id}", h.delete)
	r.Get("/api/skills/{id}/files", h.files)
	r.Get("/api/skills/{id}/file", h.file)
	r.Put("/api/skills/{id}/files", h.putFiles)
	r.Get("/api/skills/{id}/versions", h.versions)
	r.Post("/api/skills/{id}/restore", h.restore)
	return h.s
}

func (h handler) fail(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, ErrNotFound):
		httpx.Error(w, 404, "not found")
	case errors.Is(err, ErrNoVersion):
		httpx.Error(w, 404, "this version does not exist")
	case errors.Is(err, ErrExists):
		httpx.Error(w, 409, "a skill with this name already exists")
	case errors.Is(err, ErrReadOnly):
		httpx.Error(w, 409, "git skills are read-only")
	case errors.Is(err, ErrNotGit):
		httpx.Error(w, 409, "skill is not a git skill")
	default:
		var ge GitError
		if errors.As(err, &ge) {
			httpx.Error(w, 502, ge.Error())
			return
		}
		var inv InvalidError
		if errors.As(err, &inv) {
			httpx.Error(w, 400, inv.Error())
			return
		}
		httpx.Error(w, 500, "internal error")
	}
}

func (h handler) list(w http.ResponseWriter, r *http.Request) {
	out, err := h.s.List(r.Context())
	if err != nil {
		h.fail(w, err)
		return
	}
	httpx.JSON(w, 200, out)
}

func (h handler) get(w http.ResponseWriter, r *http.Request) {
	sk, err := h.s.Get(r.Context(), chi.URLParam(r, "id"))
	if err != nil {
		h.fail(w, err)
		return
	}
	httpx.JSON(w, 200, sk)
}

func (h handler) create(w http.ResponseWriter, r *http.Request) {
	if strings.HasPrefix(r.Header.Get("Content-Type"), "multipart/") {
		h.upload(w, r)
		return
	}
	var b struct {
		Name        string            `json:"name"`
		Description string            `json:"description"`
		Files       map[string]string `json:"files"`
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxUpload)
	if err := httpx.DecodeLimit(r, &b, maxUpload); err != nil {
		httpx.Error(w, 400, "invalid request body")
		return
	}
	if !ValidName(b.Name) {
		httpx.Error(w, 400, "invalid skill name: use lowercase letters, digits and dashes")
		return
	}
	files, err := inlineFiles(b.Files)
	if err != nil {
		httpx.Error(w, 400, err.Error())
		return
	}
	if _, ok := files["SKILL.md"]; !ok {
		files["SKILL.md"] = File{Data: DefaultSkillMD(b.Name, b.Description), Mode: 0o644}
	}
	sk, err := h.s.Create(r.Context(), CreateParams{Name: b.Name, SourceType: SourceInline}, files)
	h.created(w, sk, err)
}

func (h handler) created(w http.ResponseWriter, sk *Skill, err error) {
	if err != nil {
		h.fail(w, err)
		return
	}
	httpx.JSON(w, 201, sk)
}

func inlineFiles(in map[string]string) (map[string]File, error) {
	out := map[string]File{}
	if len(in) > skillpack.MaxFiles {
		return nil, errors.New("too many files")
	}
	var total int
	for p, c := range in {
		name, err := skillpack.CleanPath(p)
		if err != nil {
			return nil, err
		}
		total += len(c)
		if total > skillpack.MaxTotalBytes {
			return nil, errors.New("skill too large")
		}
		out[name] = File{Data: []byte(c), Mode: 0o644}
	}
	return out, nil
}

func (h handler) upload(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, maxUpload+(1<<20))
	if err := r.ParseMultipartForm(8 << 20); err != nil {
		httpx.Error(w, 400, "invalid upload")
		return
	}
	f, _, err := r.FormFile("file")
	if err != nil {
		httpx.Error(w, 400, "missing file field")
		return
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, maxUpload+1))
	if err != nil || len(data) > maxUpload {
		httpx.Error(w, 400, "upload too large (max 20 MiB)")
		return
	}
	files, err := ReadArchive(data)
	if err != nil {
		httpx.Error(w, 400, err.Error())
		return
	}
	md, ok := files["SKILL.md"]
	if !ok {
		httpx.Error(w, 400, "SKILL.md is required at the archive root")
		return
	}
	name, _, err := ParseFrontmatter(md.Data)
	if err != nil {
		httpx.Error(w, 400, err.Error())
		return
	}
	sk, err := h.s.Create(r.Context(), CreateParams{Name: name, SourceType: SourceUpload}, files)
	h.created(w, sk, err)
}

func (h handler) editable(w http.ResponseWriter, r *http.Request) (*Skill, bool) {
	sk, err := h.s.Get(r.Context(), chi.URLParam(r, "id"))
	if err != nil {
		h.fail(w, err)
		return nil, false
	}
	if sk.SourceType == SourceGit {
		h.fail(w, ErrReadOnly)
		return nil, false
	}
	return sk, true
}

func (h handler) patch(w http.ResponseWriter, r *http.Request) {
	defer lockSkill(chi.URLParam(r, "id"))() // read-modify-write below must not interleave
	sk, ok := h.editable(w, r)
	if !ok {
		return
	}
	var b struct {
		Description *string `json:"description"`
	}
	if err := httpx.Decode(r, &b); err != nil || b.Description == nil {
		httpx.Error(w, 400, "invalid request body")
		return
	}
	files, err := h.s.CurrentFiles(r.Context(), sk)
	if err != nil {
		h.fail(w, err)
		return
	}
	md, err := SetDescription(files["SKILL.md"].Data, *b.Description)
	if err != nil {
		httpx.Error(w, 400, err.Error())
		return
	}
	files["SKILL.md"] = File{Data: md, Mode: files["SKILL.md"].Mode}
	h.save(w, r, sk, files)
}

// save stores files as the skill's next version; the caller holds the skill's lock.
func (h handler) save(w http.ResponseWriter, r *http.Request, sk *Skill, files map[string]File) {
	if _, changed, err := h.s.saveVersion(r.Context(), sk.ID, files); err != nil {
		h.fail(w, err)
		return
	} else if changed {
		h.d.Activity.Add(r.Context(), activity.KindSkill, sk.Name, "Skill edited", map[string]any{"skillId": sk.ID})
	}
	out, err := h.s.Get(r.Context(), sk.ID)
	if err != nil {
		h.fail(w, err)
		return
	}
	httpx.JSON(w, 200, out)
}

func (h handler) delete(w http.ResponseWriter, r *http.Request) {
	if err := h.s.Delete(r.Context(), chi.URLParam(r, "id")); err != nil {
		h.fail(w, err)
		return
	}
	w.WriteHeader(204)
}

// atVersion loads the skill, at the version named by ?version=<hash> if any.
func (h handler) atVersion(r *http.Request) (*Skill, error) {
	sk, err := h.s.Get(r.Context(), chi.URLParam(r, "id"))
	if err != nil {
		return nil, err
	}
	return h.s.At(r.Context(), sk, r.URL.Query().Get("version"))
}

// restore makes a stored version the current one again. Git skills follow
// their repository, so they are pinned per device instead.
func (h handler) restore(w http.ResponseWriter, r *http.Request) {
	defer lockSkill(chi.URLParam(r, "id"))() // read-modify-write below must not interleave
	sk, ok := h.editable(w, r)
	if !ok {
		return
	}
	var b struct {
		Hash string `json:"hash"`
	}
	if err := httpx.Decode(r, &b); err != nil || b.Hash == "" {
		httpx.Error(w, 400, "invalid request body")
		return
	}
	old, err := h.s.At(r.Context(), sk, b.Hash)
	if err != nil {
		h.fail(w, err)
		return
	}
	files, err := h.s.CurrentFiles(r.Context(), old)
	if err != nil {
		h.fail(w, err)
		return
	}
	h.save(w, r, sk, files)
}

func (h handler) files(w http.ResponseWriter, r *http.Request) {
	sk, err := h.atVersion(r)
	if err != nil {
		h.fail(w, err)
		return
	}
	list, err := h.s.FileList(r.Context(), sk)
	if err != nil {
		h.fail(w, err)
		return
	}
	httpx.JSON(w, 200, list)
}

func (h handler) file(w http.ResponseWriter, r *http.Request) {
	sk, err := h.atVersion(r)
	if err != nil {
		h.fail(w, err)
		return
	}
	p, err := skillpack.CleanPath(r.URL.Query().Get("path"))
	if err != nil {
		httpx.Error(w, 400, "invalid path")
		return
	}
	files, err := h.s.CurrentFiles(r.Context(), sk)
	if err != nil {
		h.fail(w, err)
		return
	}
	f, ok := files[p]
	if !ok {
		httpx.Error(w, 404, "file not found")
		return
	}
	if bytes.IndexByte(f.Data, 0) >= 0 || !utf8.Valid(f.Data) {
		httpx.Error(w, 415, "binary file")
		return
	}
	httpx.JSON(w, 200, map[string]string{"path": p, "content": string(f.Data)})
}

func (h handler) putFiles(w http.ResponseWriter, r *http.Request) {
	defer lockSkill(chi.URLParam(r, "id"))() // read-modify-write below must not interleave
	sk, ok := h.editable(w, r)
	if !ok {
		return
	}
	var b struct {
		Files map[string]*string `json:"files"`
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxUpload)
	if err := json.NewDecoder(r.Body).Decode(&b); err != nil {
		httpx.Error(w, 400, "invalid request body")
		return
	}
	files, err := h.s.CurrentFiles(r.Context(), sk)
	if err != nil {
		h.fail(w, err)
		return
	}
	for p, c := range b.Files {
		name, err := skillpack.CleanPath(p)
		if err != nil {
			httpx.Error(w, 400, err.Error())
			return
		}
		if c == nil {
			delete(files, name)
			continue
		}
		mode := files[name].Mode // keeps the executable bit of existing files
		if _, existed := files[name]; !existed {
			mode = 0o644
		}
		files[name] = File{Data: []byte(*c), Mode: mode}
	}
	if err := checkSkillMD(files, sk.Name); err != nil {
		httpx.Error(w, 400, err.Error())
		return
	}
	if len(files) > skillpack.MaxFiles {
		httpx.Error(w, 400, "too many files")
		return
	}
	var total int
	for _, f := range files {
		total += len(f.Data)
	}
	if total > skillpack.MaxTotalBytes {
		httpx.Error(w, 400, "skill too large")
		return
	}
	h.save(w, r, sk, files)
}

func (h handler) versions(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")
	if _, err := h.s.Get(r.Context(), id); err != nil {
		h.fail(w, err)
		return
	}
	out, err := h.s.Versions(r.Context(), id)
	if err != nil {
		h.fail(w, err)
		return
	}
	httpx.JSON(w, 200, out)
}

type gitSource struct {
	URL   string   `json:"url"`
	Ref   string   `json:"ref"`
	Token string   `json:"token"` // optional access token for private repos
	Paths []string `json:"paths"`
}

func (h handler) gitScan(w http.ResponseWriter, r *http.Request) {
	var b gitSource
	if err := httpx.Decode(r, &b); err != nil {
		httpx.Error(w, 400, "invalid request body")
		return
	}
	found, err := Scan(r.Context(), b.URL, b.Ref, b.Token)
	if err != nil {
		h.fail(w, err)
		return
	}
	httpx.JSON(w, 200, map[string]any{"skills": found})
}

// gitResolve reads a pasted `npx skills add ...` command (or bare source),
// scans the repository and returns the skills it names. auto is set when the
// command picked its skills and every one was found, so the UI can import
// without asking.
func (h handler) gitResolve(w http.ResponseWriter, r *http.Request) {
	var b struct {
		Command string `json:"command"`
		Ref     string `json:"ref"` // overrides a ref from the command
		Token   string `json:"token"`
	}
	if err := httpx.Decode(r, &b); err != nil {
		httpx.Error(w, 400, "invalid request body")
		return
	}
	src, err := ParseAddCommand(b.Command)
	if err != nil {
		h.fail(w, err)
		return
	}
	if ref := strings.TrimSpace(b.Ref); ref != "" {
		src.Ref = ref
	}
	found, err := Scan(r.Context(), src.URL, src.Ref, b.Token)
	if err != nil {
		h.fail(w, err)
		return
	}
	selected, explicit, unmatched := src.Select(found)
	notes := src.Notes
	for _, u := range unmatched {
		notes = append(notes, fmt.Sprintf("No skill named %q in the repository.", u))
	}
	if src.Subpath != "" && len(selected) == 0 {
		notes = append(notes, fmt.Sprintf("No skill at %s in the repository.", src.Subpath))
	}
	httpx.JSON(w, 200, map[string]any{
		"url": src.URL, "ref": src.Ref, "skills": found, "selected": selected, "notes": notes,
		"auto": explicit && len(unmatched) == 0 && len(selected) > 0,
	})
}

func (h handler) gitImport(w http.ResponseWriter, r *http.Request) {
	var b gitSource
	if err := httpx.Decode(r, &b); err != nil {
		httpx.Error(w, 400, "invalid request body")
		return
	}
	created, skipped, err := h.s.ImportGit(r.Context(), b.URL, b.Ref, b.Token, b.Paths)
	if err != nil {
		h.fail(w, err)
		return
	}
	httpx.JSON(w, 200, map[string]any{"created": created, "skipped": skipped})
}

func (h handler) refresh(w http.ResponseWriter, r *http.Request) {
	sk, err := h.s.RefreshSkill(r.Context(), chi.URLParam(r, "id"))
	if err != nil { // a clone failure is a 502; lastError is stored on the skill
		h.fail(w, err)
		return
	}
	httpx.JSON(w, 200, sk)
}
