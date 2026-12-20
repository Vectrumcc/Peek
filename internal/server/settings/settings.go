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
	// afterRead, if set, runs between a cache-miss DB read and the cache fill
	// (tests use it to force a concurrent Set into that window).
	afterRead func()
}

func New(db *store.DB) *Store { return &Store{db: db, cache: map[string]string{}} }

// Get returns the value for key ("" when unset). A cache miss holds the
// write lock across the DB read and the cache fill, so a concurrent Set can
// never leave a stale value cached.
func (s *Store) Get(key string) string {
	s.mu.RLock()
	v, ok := s.cache[key]
	s.mu.RUnlock()
	if ok {
		return v
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if v, ok := s.cache[key]; ok {
		return v
	}
	err := s.db.SQL.QueryRow(`SELECT value FROM settings WHERE key=?`, key).Scan(&v)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return "" // transient error: do not cache
	}
	if s.afterRead != nil {
		s.afterRead()
	}
	s.cache[key] = v
	return v
}

// Set upserts key=value and invalidates the cache.
func (s *Store) Set(key, value string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, err := s.db.SQL.Exec(`INSERT INTO settings(key,value) VALUES(?,?)
		ON CONFLICT(key) DO UPDATE SET value=excluded.value`, key, value)
	delete(s.cache, key)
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
// isHTTPS says whether r arrived over HTTPS (TLS, or a trusted proxy's
// X-Forwarded-Proto); the caller decides, since forwarded headers from
// untrusted clients must not pick the scheme.
func (s *Store) ResolvePublicURL(envURL string, r *http.Request, isHTTPS bool) string {
	if v := s.Get(KeyPublicURL); v != "" {
		return strings.TrimRight(v, "/")
	}
	if envURL != "" {
		return strings.TrimRight(envURL, "/")
	}
	scheme := "http"
	if isHTTPS {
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

// ValidPublicURL reports whether v is empty or an absolute http(s) URL with
// no path (other than "/"), query, fragment or userinfo.
func ValidPublicURL(v string) bool {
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
// the effective URL for the current request; onPublicURLChange (may be nil)
// runs after a PUT changed the stored public URL, since it is part of every
// device's desired state.
func Mount(r chi.Router, s *Store, publicURL func(*http.Request) string, onPublicURLChange func()) {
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
		if b.PublicURL != nil && !ValidPublicURL(strings.TrimSpace(*b.PublicURL)) {
			httpx.Error(w, 400, "publicUrl must be empty or an http(s) URL without a path")
			return
		}
		if b.GitPollMinutes != nil && (*b.GitPollMinutes < MinGitPollMinutes || *b.GitPollMinutes > MaxGitPollMinutes) {
			httpx.Error(w, 400, "gitPollMinutes must be between 5 and 1440")
			return
		}
		if b.PublicURL != nil {
			v := strings.TrimRight(strings.TrimSpace(*b.PublicURL), "/")
			changed := v != s.Get(KeyPublicURL)
			if err := s.Set(KeyPublicURL, v); err != nil {
				httpx.Error(w, 500, "internal error")
				return
			}
			if changed && onPublicURLChange != nil {
				onPublicURLChange()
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
