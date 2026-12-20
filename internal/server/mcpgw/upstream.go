package mcpgw

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"strings"
	"sync"
	"time"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/johannSo/ai-head/internal/server/httpx"
	"github.com/johannSo/ai-head/internal/version"
)

// Timing knobs; package vars so tests can shorten them.
var (
	ConnectTimeout = 30 * time.Second // process start/initialize handshake
	ListTimeout    = 10 * time.Second // tools/list
	CallTimeout    = 60 * time.Second // tools/call
	IdleTimeout    = 15 * time.Minute // idle stdio processes are stopped
	BackoffMin     = time.Second      // first reconnect delay after a failure
	BackoffMax     = 30 * time.Second
	// A connect that hangs (rather than fails) costs its caller the whole
	// timeout, so it backs off much longer than a plain failure.
	HangBackoffMin = 10 * time.Second
	HangBackoffMax = 5 * time.Minute
)

// hangError marks a connect that ran out of time (its own timeout or the
// caller's deadline) instead of failing; the message is the wrapped error's.
type hangError struct{ error }

func (h hangError) Unwrap() error { return h.error }

// stopTimeout bounds how long closing a stdio upstream waits for the process
// to exit after its stdin is closed before it is sent SIGTERM.
const stopTimeout = 2 * time.Second

// serverConfig is the decrypted connection config of a remote MCP server.
type serverConfig struct {
	ID, Name, Transport, Command, URL string
	Args                              []string
	Env, Headers                      map[string]string // Headers: only with auth=headers
}

// upstream is the lazily connected client side of one remote MCP server.
type upstream struct {
	m     *Manager
	cfg   serverConfig
	oauth *oauthHandler // non-nil for auth=oauth

	mu         sync.Mutex
	closed     bool
	session    *mcp.ClientSession
	stderr     *tailBuffer
	connecting chan struct{} // non-nil while a connect is in progress
	failures   int           // consecutive failures, for the BackoffMin schedule
	hangs      int           // consecutive hanging connects, for the HangBackoffMin schedule
	retryAt    time.Time
	lastErr    string
	status     string // as persisted: ok|error|needs_reauth|unknown
	statusMsg  string // last_error as persisted
	tools      []*mcp.Tool
	cacheJSON  string // tools_cache as persisted
	inflight   int
	lastUse    time.Time
	idle       *time.Timer
}

// tailBuffer keeps the last bytes written to it (stderr of stdio upstreams).
type tailBuffer struct {
	mu sync.Mutex
	b  []byte
}

const tailMax = 2048

func (t *tailBuffer) Write(p []byte) (int, error) {
	t.mu.Lock()
	t.b = append(t.b, p...)
	if len(t.b) > tailMax {
		t.b = t.b[len(t.b)-tailMax:]
	}
	t.mu.Unlock()
	return len(p), nil
}

func (t *tailBuffer) String() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return strings.TrimSpace(string(t.b))
}

// headerRT adds fixed headers to every request.
type headerRT struct {
	base    http.RoundTripper
	headers map[string]string
}

func (h headerRT) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	for k, v := range h.headers {
		r.Header.Set(k, v)
	}
	return h.base.RoundTrip(r)
}

// headerClient sends the configured headers on every request but never
// follows a redirect to another host, so they cannot leak to a third party.
func headerClient(headers map[string]string) *http.Client {
	return &http.Client{
		Transport:     headerRT{base: http.DefaultTransport, headers: headers},
		CheckRedirect: httpx.SameHostRedirect,
	}
}

// childEnv is the environment of a stdio MCP child: the hub's own
// environment without its AIHEAD_* settings (secret key etc.), plus the
// server's configured env.
func childEnv(base []string, extra map[string]string) []string {
	env := make([]string, 0, len(base)+len(extra))
	for _, kv := range base {
		if !strings.HasPrefix(kv, "AIHEAD_") {
			env = append(env, kv)
		}
	}
	for k, v := range extra {
		env = append(env, k+"="+v)
	}
	return env
}

func (u *upstream) transport() (mcp.Transport, *tailBuffer) {
	if u.cfg.Transport == TransportHTTP {
		t := &mcp.StreamableClientTransport{
			Endpoint:   u.cfg.URL,
			HTTPClient: headerClient(u.cfg.Headers),
		}
		if u.oauth != nil {
			t.OAuthHandler = u.oauth
		}
		return t, nil
	}
	cmd := exec.Command(u.cfg.Command, u.cfg.Args...)
	cmd.Env = childEnv(os.Environ(), u.cfg.Env)
	tail := &tailBuffer{}
	cmd.Stderr = tail
	return &mcp.CommandTransport{Command: cmd, TerminateDuration: stopTimeout}, tail
}

// connect starts a new client session (no locking).
func (u *upstream) connect(parent context.Context) (*mcp.ClientSession, *tailBuffer, error) {
	start := time.Now()
	ctx, cancel := context.WithTimeout(parent, ConnectTimeout)
	defer cancel()
	client := mcp.NewClient(&mcp.Implementation{Name: "aihead", Version: version.Version}, &mcp.ClientOptions{
		ToolListChangedHandler: func(context.Context, *mcp.ToolListChangedRequest) {
			u.m.bg(func(ctx context.Context) { u.refresh(ctx) })
		},
	})
	t, tail := u.transport()
	cs, err := client.Connect(ctx, t, nil)
	if err != nil {
		switch {
		case errors.Is(parent.Err(), context.DeadlineExceeded):
			err = fmt.Errorf("connect timed out after %s (caller deadline)", time.Since(start).Round(time.Millisecond))
			err = hangError{err}
		case errors.Is(ctx.Err(), context.DeadlineExceeded):
			err = fmt.Errorf("connect timed out after %s", ConnectTimeout)
			err = hangError{err}
		}
		return nil, nil, withStderr(fmt.Errorf("connect: %w", err), tail)
	}
	return cs, tail, nil
}

func withStderr(err error, tail *tailBuffer) error {
	if tail == nil {
		return err
	}
	if s := tail.String(); s != "" {
		return fmt.Errorf("%w (stderr: %s)", err, s)
	}
	return err
}

// ErrClosed is returned once the upstream or manager has been closed.
var ErrClosed = errors.New("mcp upstream closed")

// acquire returns the live session, connecting if needed, and marks it in use
// (callers must call u.end()). While a previous failure's backoff is running
// it fails fast.
func (u *upstream) acquire(ctx context.Context) (*mcp.ClientSession, error) {
	for {
		u.mu.Lock()
		if u.closed {
			u.mu.Unlock()
			return nil, ErrClosed
		}
		if err := u.reauthLocked(); err != nil {
			// Only the owner can fix this: fail at once, never dial.
			cs := u.session
			u.session = nil
			u.mu.Unlock()
			if cs != nil {
				u.m.closeSession(cs)
			}
			return nil, err
		}
		switch {
		case u.session != nil:
			cs := u.session
			u.inflight++
			u.lastUse = time.Now()
			u.mu.Unlock()
			return cs, nil
		case u.connecting != nil:
			ch := u.connecting
			u.mu.Unlock()
			select {
			case <-ch:
				continue
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		case time.Now().Before(u.retryAt):
			err := fmt.Errorf("upstream unavailable, retrying in %s: %s",
				time.Until(u.retryAt).Round(100*time.Millisecond), u.lastErr)
			u.mu.Unlock()
			return nil, err
		}
		ch := make(chan struct{})
		u.connecting = ch
		u.mu.Unlock()

		cs, tail, err := u.connect(ctx)

		u.mu.Lock()
		u.connecting = nil
		close(ch)
		if u.closed {
			u.mu.Unlock()
			if cs != nil {
				cs.Close()
			}
			return nil, ErrClosed
		}
		if err != nil {
			// A caller cancelling is not an upstream failure, but a connect
			// that outlasted the caller's deadline is: back off instead of
			// starting another doomed connect on the next request.
			if hang := isHang(err); hang || ctx.Err() == nil {
				u.failLocked(err, hang)
			}
			u.mu.Unlock()
			return nil, err
		}
		u.session, u.stderr = cs, tail
		u.failures, u.hangs, u.retryAt, u.lastErr = 0, 0, time.Time{}, ""
		u.inflight++
		u.lastUse = time.Now()
		u.mu.Unlock()
		u.setStatus(StatusOK, "")
		go u.watch(cs, tail)
		return cs, nil
	}
}

// watch notices an upstream that goes away on its own (process crash, HTTP
// session lost).
func (u *upstream) watch(cs *mcp.ClientSession, tail *tailBuffer) {
	cs.Wait()
	u.fail(cs, withStderr(errors.New("upstream exited"), tail))
}

// fail records a failure of session cs (if it is still the current one):
// drops it, schedules the backoff and persists status=error.
func (u *upstream) fail(cs *mcp.ClientSession, err error) {
	u.mu.Lock()
	if u.closed || u.session != cs {
		u.mu.Unlock()
		return
	}
	u.session = nil
	u.failLocked(err, false)
	u.mu.Unlock()
	u.m.closeSession(cs)
}

// reauthLocked returns an error (and persists status needs_reauth) when the
// server's OAuth sign-in is missing or no longer valid.
func (u *upstream) reauthLocked() error {
	if u.oauth == nil {
		return nil
	}
	reason := u.oauth.needsReauth()
	if reason == "" {
		return nil
	}
	err := fmt.Errorf("%w (%s)", ErrNeedsReauth, reason)
	u.setStatusLocked(StatusNeedsReauth, err.Error())
	return err
}

func isHang(err error) bool {
	var h hangError
	return errors.As(err, &h)
}

// backoff is min doubled for each failure after the first, capped at max.
func backoff(minD, maxD time.Duration, failures int) time.Duration {
	d := minD << (failures - 1)
	if d > maxD || d <= 0 {
		return maxD
	}
	return d
}

// failLocked schedules the reconnect backoff and persists the error status:
// BackoffMin doubling up to BackoffMax, or for a hanging connect
// HangBackoffMin up to HangBackoffMax. A failure caused by a lost OAuth
// sign-in is recorded as needs_reauth instead (no backoff: acquire fails
// fast until the owner signs in again).
func (u *upstream) failLocked(err error, hang bool) {
	if u.reauthLocked() != nil {
		return
	}
	var d time.Duration
	if hang {
		u.hangs++
		d = backoff(HangBackoffMin, HangBackoffMax, u.hangs)
	} else {
		u.failures++
		d = backoff(BackoffMin, BackoffMax, u.failures)
	}
	u.retryAt = time.Now().Add(d)
	u.lastErr = err.Error()
	u.setStatusLocked(StatusError, u.lastErr)
}

func (u *upstream) setStatus(status, msg string) {
	u.mu.Lock()
	defer u.mu.Unlock()
	u.setStatusLocked(status, msg)
}

func (u *upstream) setStatusLocked(status, msg string) {
	if u.closed || u.status == status && u.statusMsg == msg {
		return
	}
	prev := u.status
	u.status, u.statusMsg = status, msg
	u.m.saveStatus(u.cfg.ID, status, msg)
	switch {
	case status == StatusError && prev != StatusError:
		u.m.logError(u.cfg.Name, msg)
	case status == StatusNeedsReauth && prev != StatusNeedsReauth:
		u.m.logNeedsReauth(u.cfg.Name)
	}
}

// refresh lists the upstream's tools, updates the caches and fires
// OnToolsChanged when the list changed.
func (u *upstream) refresh(ctx context.Context) ([]*mcp.Tool, error) {
	cs, err := u.acquire(ctx)
	if err != nil {
		return nil, err
	}
	defer u.end()
	start := time.Now()
	lctx, cancel := context.WithTimeout(ctx, ListTimeout)
	defer cancel()
	tools := []*mcp.Tool{}
	for t, err := range cs.Tools(lctx, nil) {
		if err != nil {
			switch {
			case errors.Is(ctx.Err(), context.DeadlineExceeded):
				// The caller's deadline (e.g. the gateway's per-server
				// bound) fired first; still an unresponsive upstream.
				err = fmt.Errorf("tools/list timed out after %s (caller deadline)",
					time.Since(start).Round(time.Millisecond))
			case ctx.Err() != nil:
				return nil, ctx.Err() // caller gave up; not the upstream's fault
			case errors.Is(lctx.Err(), context.DeadlineExceeded):
				err = fmt.Errorf("tools/list timed out after %s", ListTimeout)
			}
			err = fmt.Errorf("tools/list: %w", err)
			u.fail(cs, err)
			return nil, err
		}
		tools = append(tools, t)
	}
	raw, err := json.Marshal(tools)
	if err != nil {
		return nil, err
	}
	u.mu.Lock()
	if u.closed {
		u.mu.Unlock()
		return tools, nil
	}
	u.tools = tools
	changed := string(raw) != u.cacheJSON
	u.cacheJSON = string(raw)
	if changed {
		// Under u.mu so a concurrent close (Reload) cannot be overwritten.
		u.m.saveTools(u.cfg.ID, string(raw))
	}
	u.setStatusLocked(StatusOK, "")
	u.mu.Unlock()
	if changed {
		u.m.fire(u.cfg.ID)
	}
	return tools, nil
}

// call invokes one tool on the upstream.
func (u *upstream) call(ctx context.Context, tool string, args json.RawMessage) (*mcp.CallToolResult, error) {
	cs, err := u.acquire(ctx)
	if err != nil {
		return nil, err
	}
	defer u.end()
	if len(args) == 0 || string(args) == "null" {
		args = json.RawMessage(`{}`)
	}
	cctx, cancel := context.WithTimeout(ctx, CallTimeout)
	defer cancel()
	res, err := cs.CallTool(cctx, &mcp.CallToolParams{Name: tool, Arguments: args})
	if err != nil {
		var wire *jsonrpc.Error
		switch {
		case errors.As(err, &wire):
			// A JSON-RPC error response: the upstream is alive.
		case errors.Is(cctx.Err(), context.DeadlineExceeded):
			err = fmt.Errorf("tools/call %s timed out after %s", tool, CallTimeout)
		case ctx.Err() != nil:
			// The caller went away.
		default:
			u.mu.Lock()
			tail := u.stderr
			u.mu.Unlock()
			err = withStderr(err, tail)
			u.fail(cs, err)
		}
		return nil, err
	}
	return res, nil
}

func (u *upstream) end() {
	u.mu.Lock()
	u.inflight--
	u.lastUse = time.Now()
	u.armIdleLocked()
	u.mu.Unlock()
}

// armIdleLocked (re)starts the idle timer of stdio upstreams.
func (u *upstream) armIdleLocked() {
	if u.cfg.Transport != TransportStdio || u.closed {
		return
	}
	if u.idle == nil {
		u.idle = time.AfterFunc(IdleTimeout, u.idleCheck)
	} else {
		u.idle.Reset(IdleTimeout)
	}
}

func (u *upstream) idleCheck() {
	u.mu.Lock()
	cs := u.session
	if u.closed || cs == nil {
		u.mu.Unlock()
		return
	}
	if u.inflight > 0 || time.Since(u.lastUse) < IdleTimeout {
		u.idle.Reset(max(IdleTimeout-time.Since(u.lastUse), 10*time.Millisecond))
		u.mu.Unlock()
		return
	}
	u.session = nil // an idle stop is not a failure
	u.mu.Unlock()
	u.m.closeSession(cs)
}

func (u *upstream) connected() bool {
	u.mu.Lock()
	defer u.mu.Unlock()
	return u.session != nil
}

// detach marks the upstream closed (no further DB writes, no new sessions)
// and returns its live session, if any, for the caller to close.
func (u *upstream) detach() *mcp.ClientSession {
	u.mu.Lock()
	defer u.mu.Unlock()
	u.closed = true
	cs := u.session
	u.session = nil
	if u.idle != nil {
		u.idle.Stop()
	}
	return cs
}

// close shuts the upstream down for good (synchronously).
func (u *upstream) close() {
	if cs := u.detach(); cs != nil {
		cs.Close()
	}
}
