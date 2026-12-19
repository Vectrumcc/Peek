// Package settings stores hub settings (key/value) with an in-memory cache,
// resolves the effective public URL and serves GET/PUT /api/settings.
package settings

import (
	"database/sql"
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"

	"github.com/go-chi/chi/v5"

	"github.com/johannSo/ai-head/internal/server/httpx"
	"github.com/johannSo/ai-head/internal/server/store"
)

const (
	KeyPublicURL  = "public_url"
	KeyGitPollMin = "git_poll_minutes"

	DefaultGitPollMinutes = 60
	MinGitPollMinutes     = 5
	MaxGitPollMinutes     = 1440
)

// Store reads and writes settings rows. Reads are cached until the next Set.
type Store struct {
	db    *store.DB
	mu    sync.RWMutex
	cache map[string]string
}

func New(db *store.DB) *Store { return &Store{db: db, cache: map[string]string{}} }

// Get returns the value for key ("" when unset).
func (s *Store) Get(key string) string {
	s.mu.RLock()
	v, ok := s.cache[key]
	s.mu.RUnlock()
	if ok {
		return v
	}
	err := s.db.SQL.QueryRow(`SELECT value FROM settings WHERE key=?`, key).Scan(&v)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return "" // transient error: do not cache
	}
	s.mu.Lock()
	s.cache[key] = v
	s.mu.Unlock()
	return v
}

// Set upserts key=value and invalidates the cache.
func (s *Store) Set(key, value string) error {
	_, err := s.db.SQL.Exec(`INSERT INTO settings(key,value) VALUES(?,?)
		ON CONFLICT(key) DO UPDATE SET value=excluded.value`, key, value)
	s.mu.Lock()
	delete(s.cache, key)
	s.mu.Unlock()
	return err
}

// GitPollMinutes returns the configured poll interval or the default.
func (s *Store) GitPollMinutes() int {
	n, err := strconv.Atoi(s.Get(KeyGitPollMin))
	if err != nil || n <= 0 {
		return DefaultGitPollMinutes
	}
	return n
}

// ResolvePublicURL: settings.public_url, then envURL, then scheme://Host of r.
func (s *Store) ResolvePublicURL(envURL string, r *http.Request) string {
	if v := s.Get(KeyPublicURL); v != "" {
		return strings.TrimRight(v, "/")
	}
	if envURL != "" {
		return strings.TrimRight(envURL, "/")
	}
	scheme := "http"
	if r.TLS != nil || r.Header.Get("X-Forwarded-Proto") == "https" {
		scheme = "https"
	}
	return scheme + "://" + r.Host
}

type response struct {
	PublicURL          string `json:"publicUrl"`
	GitPollMinutes     int    `json:"gitPollMinutes"`
	EffectivePublicURL string `json:"effectivePublicUrl"`
}

type putBody struct {
	PublicURL      *string `json:"publicUrl"`
	GitPollMinutes *int    `json:"gitPollMinutes"`
}

func validPublicURL(v string) bool {
	if v == "" {
		return true
	}
	u, err := url.Parse(v)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return false
	}
	return (u.Path == "" || u.Path == "/") && u.RawQuery == "" && u.Fragment == "" && u.User == nil
}

// Mount registers GET/PUT /api/settings (session group). publicURL resolves
// the effective URL for the current request.
func Mount(r chi.Router, s *Store, publicURL func(*http.Request) string) {
	current := func(req *http.Request) response {
		return response{
			PublicURL:          s.Get(KeyPublicURL),
			GitPollMinutes:     s.GitPollMinutes(),
			EffectivePublicURL: publicURL(req),
		}
	}
	r.Get("/api/settings", func(w http.ResponseWriter, req *http.Request) {
		httpx.JSON(w, 200, current(req))
	})
	r.Put("/api/settings", func(w http.ResponseWriter, req *http.Request) {
		var b putBody
		if err := httpx.Decode(req, &b); err != nil {
			httpx.Error(w, 400, "invalid request body")
			return
		}
		if b.PublicURL != nil && !validPublicURL(strings.TrimSpace(*b.PublicURL)) {
			httpx.Error(w, 400, "publicUrl must be empty or an http(s) URL without a path")
			return
		}
		if b.GitPollMinutes != nil && (*b.GitPollMinutes < MinGitPollMinutes || *b.GitPollMinutes > MaxGitPollMinutes) {
			httpx.Error(w, 400, "gitPollMinutes must be between 5 and 1440")
			return
		}
		if b.PublicURL != nil {
			v := strings.TrimRight(strings.TrimSpace(*b.PublicURL), "/")
			if err := s.Set(KeyPublicURL, v); err != nil {
				httpx.Error(w, 500, "internal error")
				return
			}
		}
		if b.GitPollMinutes != nil {
			if err := s.Set(KeyGitPollMin, strconv.Itoa(*b.GitPollMinutes)); err != nil {
				httpx.Error(w, 500, "internal error")
				return
			}
		}
		httpx.JSON(w, 200, current(req))
	})
}
