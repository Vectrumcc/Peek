// Package auth implements single-owner setup, login sessions and password change.
package auth

import (
	"context"
	"crypto/subtle"
	"database/sql"
	"errors"
	"net"
	"net/http"
	"net/netip"
	"strings"
	"sync"
	"time"

	"github.com/go-chi/chi/v5"
	"golang.org/x/crypto/bcrypt"

	"github.com/johannSo/ai-head/internal/server/crypto"
	"github.com/johannSo/ai-head/internal/server/deps"
	"github.com/johannSo/ai-head/internal/server/devices"
	"github.com/johannSo/ai-head/internal/server/httpx"
	"github.com/johannSo/ai-head/internal/server/store"
)

const (
	CookieName      = "aihead_session"
	SessionTTL      = 30 * 24 * time.Hour
	MinPasswordLen  = 8
	maxLoginFails   = 10
	maxSetupFails   = 5
	loginFailWindow = time.Minute
)

var (
	ErrSetupDone      = errors.New("setup already completed")
	ErrBadCredentials = errors.New("invalid username or password")
	ErrWeakPassword   = errors.New("password must be at least 8 characters")
	ErrRateLimited    = errors.New("too many failed attempts")
	ErrBadSetupCode   = errors.New("invalid setup code")
)

type User struct {
	ID       string `json:"id"`
	Username string `json:"username"`
}

type Service struct {
	db *store.DB
	rl *limiter // failed logins
	sl *limiter // failed setup codes

	codeMu    sync.Mutex
	setupCode string // XXXX-XXXX; empty once setup is done or not generated
}

func NewService(db *store.DB) *Service {
	return &Service{db: db,
		rl: &limiter{fails: map[string][]time.Time{}, max: maxLoginFails},
		sl: &limiter{fails: map[string][]time.Time{}, max: maxSetupFails}}
}

// InitSetupCode generates the first-run setup code if no owner exists yet and
// returns it ("" when setup is already done). Calling it again keeps the code.
func (s *Service) InitSetupCode(ctx context.Context) (string, error) {
	need, err := s.NeedsSetup(ctx)
	if err != nil || !need {
		return "", err
	}
	s.codeMu.Lock()
	defer s.codeMu.Unlock()
	if s.setupCode == "" {
		if s.setupCode, err = devices.NewUserCode(); err != nil {
			s.setupCode = ""
			return "", err
		}
	}
	return s.setupCode, nil
}

// SetupCode is the current in-memory setup code ("" if none).
func (s *Service) SetupCode() string {
	s.codeMu.Lock()
	defer s.codeMu.Unlock()
	return s.setupCode
}

func normalizeSetupCode(c string) string {
	return strings.ToUpper(strings.NewReplacer("-", "", " ", "").Replace(strings.TrimSpace(c)))
}

func (s *Service) checkSetupCode(given string) bool {
	want := normalizeSetupCode(s.SetupCode())
	if want == "" {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(want), []byte(normalizeSetupCode(given))) == 1
}

var dummyHash, _ = bcrypt.GenerateFromPassword([]byte("dummy"), bcrypt.DefaultCost)

// NeedsSetup reports whether no owner exists yet.
func (s *Service) NeedsSetup(ctx context.Context) (bool, error) {
	var n int
	err := s.db.SQL.QueryRowContext(ctx, `SELECT COUNT(*) FROM users`).Scan(&n)
	return n == 0, err
}

// Setup creates the owner; only the first call succeeds.
func (s *Service) Setup(ctx context.Context, user, pass string) error {
	user = strings.TrimSpace(user)
	if user == "" {
		return errors.New("username required")
	}
	if len(pass) < MinPasswordLen {
		return ErrWeakPassword
	}
	h, err := bcrypt.GenerateFromPassword([]byte(pass), bcrypt.DefaultCost)
	if err != nil {
		return err
	}
	res, err := s.db.SQL.ExecContext(ctx,
		`INSERT INTO users(id, username, password_hash, created_at)
		 SELECT ?,?,?,? WHERE NOT EXISTS (SELECT 1 FROM users)`,
		store.NewID(), user, string(h), time.Now().UnixMilli())
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrSetupDone
	}
	s.codeMu.Lock()
	s.setupCode = ""
	s.codeMu.Unlock()
	return nil
}

// Login verifies credentials and returns a new session token (valid 30 days).
func (s *Service) Login(ctx context.Context, user, pass string) (string, error) {
	var id, hash string
	err := s.db.SQL.QueryRowContext(ctx, `SELECT id, password_hash FROM users WHERE username=?`, user).Scan(&id, &hash)
	if errors.Is(err, sql.ErrNoRows) {
		bcrypt.CompareHashAndPassword(dummyHash, []byte(pass))
		return "", ErrBadCredentials
	}
	if err != nil {
		return "", err
	}
	if bcrypt.CompareHashAndPassword([]byte(hash), []byte(pass)) != nil {
		return "", ErrBadCredentials
	}
	return s.newSession(ctx, id)
}

func (s *Service) newSession(ctx context.Context, userID string) (string, error) {
	tok := crypto.NewToken("aih_ses_")
	_, err := s.db.SQL.ExecContext(ctx, `INSERT INTO sessions(token_hash, user_id, expires_at) VALUES(?,?,?)`,
		crypto.HashToken(tok), userID, time.Now().Add(SessionTTL).UnixMilli())
	if err != nil {
		return "", err
	}
	// Opportunistic cleanup of expired sessions.
	s.db.SQL.ExecContext(ctx, `DELETE FROM sessions WHERE expires_at < ?`, time.Now().UnixMilli())
	return tok, nil
}

func (s *Service) Logout(ctx context.Context, token string) error {
	_, err := s.db.SQL.ExecContext(ctx, `DELETE FROM sessions WHERE token_hash=?`, crypto.HashToken(token))
	return err
}

// UserFromSession resolves a session token to its user.
func (s *Service) UserFromSession(ctx context.Context, token string) (*User, error) {
	var u User
	err := s.db.SQL.QueryRowContext(ctx,
		`SELECT u.id, u.username FROM sessions s JOIN users u ON u.id=s.user_id
		 WHERE s.token_hash=? AND s.expires_at > ?`,
		crypto.HashToken(token), time.Now().UnixMilli()).Scan(&u.ID, &u.Username)
	if err != nil {
		return nil, err
	}
	return &u, nil
}

// ChangePassword verifies the current password, sets the new one and revokes
// all other sessions of the user.
func (s *Service) ChangePassword(ctx context.Context, userID, keepToken, current, next string) error {
	if len(next) < MinPasswordLen {
		return ErrWeakPassword
	}
	var hash string
	if err := s.db.SQL.QueryRowContext(ctx, `SELECT password_hash FROM users WHERE id=?`, userID).Scan(&hash); err != nil {
		return err
	}
	if bcrypt.CompareHashAndPassword([]byte(hash), []byte(current)) != nil {
		return ErrBadCredentials
	}
	h, err := bcrypt.GenerateFromPassword([]byte(next), bcrypt.DefaultCost)
	if err != nil {
		return err
	}
	if _, err := s.db.SQL.ExecContext(ctx, `UPDATE users SET password_hash=? WHERE id=?`, string(h), userID); err != nil {
		return err
	}
	_, err = s.db.SQL.ExecContext(ctx, `DELETE FROM sessions WHERE user_id=? AND token_hash<>?`, userID, crypto.HashToken(keepToken))
	return err
}

// limiter counts failures per IP in a sliding one-minute window.
type limiter struct {
	mu    sync.Mutex
	fails map[string][]time.Time
	max   int
}

func (l *limiter) prune(ip string, now time.Time) []time.Time {
	var keep []time.Time
	for _, t := range l.fails[ip] {
		if now.Sub(t) < loginFailWindow {
			keep = append(keep, t)
		}
	}
	if len(keep) == 0 {
		delete(l.fails, ip)
	} else {
		l.fails[ip] = keep
	}
	return keep
}

func (l *limiter) blocked(ip string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return len(l.prune(ip, time.Now())) >= l.max
}

func (l *limiter) fail(ip string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := time.Now()
	l.prune(ip, now)
	l.fails[ip] = append(l.fails[ip], now)
}

// ClientIP is the connection's remote address, unless that address is a
// trusted proxy: then X-Forwarded-For is walked from the right and the first
// hop that is not itself a trusted proxy is the client. X-Forwarded-For is
// client-controlled, so it is never believed from anyone else.
func ClientIP(r *http.Request, trusted []netip.Prefix) string {
	h, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		h = r.RemoteAddr
	}
	if !isTrusted(h, trusted) {
		return h
	}
	var hops []string
	for _, v := range r.Header.Values("X-Forwarded-For") {
		hops = append(hops, strings.Split(v, ",")...)
	}
	for i := len(hops) - 1; i >= 0; i-- {
		hop := strings.TrimSpace(hops[i])
		a, err := netip.ParseAddr(hop)
		if err != nil {
			return h // malformed chain: fall back to the proxy itself
		}
		if !isTrusted(hop, trusted) {
			return a.Unmap().String()
		}
	}
	return h
}

func isTrusted(ip string, trusted []netip.Prefix) bool {
	a, err := netip.ParseAddr(ip)
	if err != nil {
		return false
	}
	a = a.Unmap()
	for _, p := range trusted {
		if p.Contains(a) {
			return true
		}
	}
	return false
}

func isSecure(r *http.Request) bool {
	return r.TLS != nil || r.Header.Get("X-Forwarded-Proto") == "https"
}

func setCookie(w http.ResponseWriter, r *http.Request, tok string, maxAge int) {
	http.SetCookie(w, &http.Cookie{
		Name: CookieName, Value: tok, Path: "/", MaxAge: maxAge,
		HttpOnly: true, SameSite: http.SameSiteStrictMode, Secure: isSecure(r),
	})
}

type credentials struct {
	Username string `json:"username"`
	Password string `json:"password"`
}

// MountPublic registers /api/setup/status, /api/setup and /api/auth/login.
func MountPublic(r chi.Router, d *deps.Deps) {
	svc := serviceFor(d)
	r.Get("/api/setup/status", func(w http.ResponseWriter, req *http.Request) {
		need, err := svc.NeedsSetup(req.Context())
		if err != nil {
			httpx.Error(w, 500, "internal error")
			return
		}
		httpx.JSON(w, 200, map[string]bool{"needsSetup": need, "codeRequired": true})
	})
	r.Post("/api/setup", func(w http.ResponseWriter, req *http.Request) {
		ip := ClientIP(req, d.Cfg.TrustedProxies)
		if svc.sl.blocked(ip) {
			w.Header().Set("Retry-After", "60")
			httpx.Error(w, 429, ErrRateLimited.Error())
			return
		}
		var b struct {
			credentials
			SetupCode string `json:"setupCode"`
		}
		if err := httpx.Decode(req, &b); err != nil {
			httpx.Error(w, 400, "invalid request body")
			return
		}
		c := b.credentials
		if need, err := svc.NeedsSetup(req.Context()); err == nil && !need {
			httpx.Error(w, 409, ErrSetupDone.Error())
			return
		}
		if !svc.checkSetupCode(b.SetupCode) {
			svc.sl.fail(ip)
			httpx.Error(w, 403, ErrBadSetupCode.Error())
			return
		}
		switch err := svc.Setup(req.Context(), c.Username, c.Password); {
		case errors.Is(err, ErrSetupDone):
			httpx.Error(w, 409, err.Error())
			return
		case err != nil:
			if errors.Is(err, ErrWeakPassword) || err.Error() == "username required" {
				httpx.Error(w, 400, err.Error())
			} else {
				httpx.Error(w, 500, "internal error")
			}
			return
		}
		tok, err := svc.Login(req.Context(), strings.TrimSpace(c.Username), c.Password)
		if err != nil {
			httpx.Error(w, 500, "internal error")
			return
		}
		setCookie(w, req, tok, int(SessionTTL.Seconds()))
		httpx.JSON(w, 201, map[string]string{"username": strings.TrimSpace(c.Username)})
	})
	r.Post("/api/auth/login", func(w http.ResponseWriter, req *http.Request) {
		ip := ClientIP(req, d.Cfg.TrustedProxies)
		if svc.rl.blocked(ip) {
			w.Header().Set("Retry-After", "60")
			httpx.Error(w, 429, ErrRateLimited.Error())
			return
		}
		var c credentials
		if err := httpx.Decode(req, &c); err != nil {
			httpx.Error(w, 400, "invalid request body")
			return
		}
		tok, err := svc.Login(req.Context(), c.Username, c.Password)
		if errors.Is(err, ErrBadCredentials) {
			svc.rl.fail(ip)
			httpx.Error(w, 401, err.Error())
			return
		}
		if err != nil {
			httpx.Error(w, 500, "internal error")
			return
		}
		setCookie(w, req, tok, int(SessionTTL.Seconds()))
		httpx.JSON(w, 200, map[string]string{"username": c.Username})
	})
}

// MountSession registers /api/auth/{logout,me,password}; mount behind RequireSession + CSRF.
func MountSession(r chi.Router, d *deps.Deps) {
	svc := serviceFor(d)
	r.Post("/api/auth/logout", func(w http.ResponseWriter, req *http.Request) {
		if c, err := req.Cookie(CookieName); err == nil {
			svc.Logout(req.Context(), c.Value)
		}
		setCookie(w, req, "", -1)
		w.WriteHeader(http.StatusNoContent)
	})
	r.Get("/api/auth/me", func(w http.ResponseWriter, req *http.Request) {
		httpx.JSON(w, 200, UserFrom(req.Context()))
	})
	r.Post("/api/auth/password", func(w http.ResponseWriter, req *http.Request) {
		var b struct {
			CurrentPassword string `json:"currentPassword"`
			NewPassword     string `json:"newPassword"`
		}
		if err := httpx.Decode(req, &b); err != nil {
			httpx.Error(w, 400, "invalid request body")
			return
		}
		c, _ := req.Cookie(CookieName)
		err := svc.ChangePassword(req.Context(), UserFrom(req.Context()).ID, c.Value, b.CurrentPassword, b.NewPassword)
		switch {
		case errors.Is(err, ErrWeakPassword):
			httpx.Error(w, 400, err.Error())
		case errors.Is(err, ErrBadCredentials):
			httpx.Error(w, 403, "current password is incorrect")
		case err != nil:
			httpx.Error(w, 500, "internal error")
		default:
			w.WriteHeader(http.StatusNoContent)
		}
	})
}

// One Service (and thus one rate limiter) per Deps.
var (
	svcMu sync.Mutex
	svcs  = map[*deps.Deps]*Service{}
)

// ServiceFor returns the shared auth Service of d.
func ServiceFor(d *deps.Deps) *Service { return serviceFor(d) }

func serviceFor(d *deps.Deps) *Service {
	svcMu.Lock()
	defer svcMu.Unlock()
	if s, ok := svcs[d]; ok {
		return s
	}
	s := NewService(d.DB)
	svcs[d] = s
	return s
}
