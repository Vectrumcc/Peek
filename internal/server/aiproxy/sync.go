package aiproxy

import (
	"context"
	"errors"
	"log"
	"sync"
	"time"

	"github.com/johannSo/ai-head/internal/server/cliproxy"
	"github.com/johannSo/ai-head/internal/server/deps"
)

// Loop timings (variables so tests can shorten them).
var (
	retryEvery  = 10 * time.Second // until the first successful sync
	resyncEvery = 5 * time.Minute
	probeEvery  = 30 * time.Second
)

// SidecarStatus is what the UI shows about the CLIProxyAPI sidecar.
type SidecarStatus struct {
	Configured bool      `json:"configured"`
	Healthy    bool      `json:"healthy"`
	Error      string    `json:"error"`
	LastSync   time.Time `json:"lastSync"`
	// AccountsCount is OAuth credentials plus provider keys, refreshed by the
	// health probe; it keeps its last value when the sidecar can't be asked.
	AccountsCount int `json:"accountsCount"`
}

// syncState is the per-Deps sync bookkeeping. Deps is a leaf package, so the
// state lives here, keyed by the *Deps.
type syncState struct {
	syncMu sync.Mutex // serialises SyncKeys: each PUT is a full replace
	kick   chan struct{}

	mu        sync.Mutex
	healthy   bool
	healthErr string
	syncErr   string
	lastSync  time.Time
	accounts  int
	usageMu   sync.Mutex // serialises PollUsage; guards pending
	pending   []cliproxy.UsageRecord
	rejected  bool // management key rejected: never contact management again
	setupErr  string
	adminMu   sync.Mutex // serialises read-modify-write of provider key lists
}

// MgmtRejected is shown when CLIProxyAPI answered 401/403 to the management key.
const MgmtRejected = "CLIProxyAPI rejected the management key"

// SetSetupError records why the sidecar client could not be set up at startup
// (AIHEAD_CLIPROXY_URL was set but Secret/config writing failed).
func SetSetupError(d *deps.Deps, msg string) {
	s := stateOf(d)
	s.mu.Lock()
	s.setupErr = msg
	s.mu.Unlock()
}

var states sync.Map // *deps.Deps -> *syncState

func stateOf(d *deps.Deps) *syncState {
	if v, ok := states.Load(d); ok {
		return v.(*syncState)
	}
	v, _ := states.LoadOrStore(d, &syncState{kick: make(chan struct{}, 1)})
	return v.(*syncState)
}

// Status reports the sidecar's configured/health/sync state.
func Status(d *deps.Deps) SidecarStatus {
	s := stateOf(d)
	s.mu.Lock()
	defer s.mu.Unlock()
	st := SidecarStatus{Configured: d.AI != nil || s.setupErr != "", Healthy: s.healthy && !s.rejected, LastSync: s.lastSync, AccountsCount: s.accounts}
	switch {
	case d.AI == nil:
		st.Error = s.setupErr
	case s.rejected:
		st.Error = MgmtRejected
	case s.syncErr != "":
		st.Error = s.syncErr
	default:
		st.Error = s.healthErr
	}
	return st
}

// Kick asks the sync loop to reconcile now. It never blocks and coalesces
// bursts into one sync.
func Kick(d *deps.Deps) {
	select {
	case stateOf(d).kick <- struct{}{}:
	default:
	}
}

// SyncKeys replaces the sidecar's client key list with the hub-internal key
// plus every stored device/manual key. The list is never empty. After the
// management key was rejected it returns ErrUnauthorized without making a
// request (repeated failures get the hub's IP banned).
func SyncKeys(ctx context.Context, d *deps.Deps) error {
	if d.AI == nil {
		return cliproxy.ErrNotConfigured
	}
	s := stateOf(d)
	s.syncMu.Lock()
	defer s.syncMu.Unlock()
	s.mu.Lock()
	rejected := s.rejected
	s.mu.Unlock()
	if rejected {
		return cliproxy.ErrUnauthorized
	}

	err := putKeys(ctx, d)

	s.mu.Lock()
	defer s.mu.Unlock()
	switch {
	case err == nil:
		s.syncErr, s.lastSync = "", time.Now()
	case errors.Is(err, cliproxy.ErrUnauthorized):
		s.rejected = true
		s.syncErr = MgmtRejected
	default:
		s.syncErr = "key sync failed: " + err.Error()
	}
	return err
}

func putKeys(ctx context.Context, d *deps.Deps) error {
	internal, err := cliproxy.Secret(ctx, d.DB, d.Box, "internal_key")
	if err != nil {
		return err
	}
	keys := []string{internal}
	seen := map[string]bool{internal: true}
	rows, err := d.DB.SQL.QueryContext(ctx, `SELECT key_enc FROM ai_keys WHERE key_enc<>'' ORDER BY created_at, id`)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var enc string
		if err := rows.Scan(&enc); err != nil {
			return err
		}
		b, err := d.Box.Open(enc)
		if err != nil {
			return err
		}
		if k := string(b); k != "" && !seen[k] {
			seen[k] = true
			keys = append(keys, k)
		}
	}
	if err := rows.Err(); err != nil {
		return err
	}
	rows.Close()
	return d.AI.PutClientKeys(ctx, keys)
}

// RunSync keeps the sidecar's client keys in step with ai_keys until ctx ends:
// a sync at start (retried every 10 s until it succeeds), then every 5 minutes
// and on every Kick or device change. A rejected management key stops all
// syncing. The sidecar's health is probed every 30 s. It never blocks startup
// of anything else: run it in a goroutine.
func RunSync(ctx context.Context, d *deps.Deps) {
	if d.AI == nil {
		return
	}
	s := stateOf(d)
	if d.Events != nil {
		d.Events.OnNotify(func(string) { Kick(d) }) // revoke/delete/key changes
	}
	synced := false
	sync := func() {
		s.mu.Lock()
		rejected := s.rejected
		s.mu.Unlock()
		if rejected {
			return
		}
		sctx, cancel := context.WithTimeout(ctx, 15*time.Second)
		defer cancel()
		err := SyncKeys(sctx, d)
		synced = err == nil
		if errors.Is(err, cliproxy.ErrUnauthorized) {
			log.Printf("aiproxy: sidecar management key rejected; key sync stopped until restart")
		} else if err != nil && ctx.Err() == nil {
			log.Printf("aiproxy: sidecar key sync: %v", err)
		}
	}
	probe := func() {
		pctx, cancel := context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
		err := d.AI.Healthy(pctx)
		s.mu.Lock()
		s.healthy, s.healthErr = err == nil, ""
		if err != nil {
			s.healthErr = "sidecar unreachable"
		}
		s.mu.Unlock()
		if err == nil {
			refreshAccounts(pctx, d)
		}
	}

	probe()
	sync()
	retry, resync, check := time.NewTicker(retryEvery), time.NewTicker(resyncEvery), time.NewTicker(probeEvery)
	defer retry.Stop()
	defer resync.Stop()
	defer check.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-s.kick:
			sync()
		case <-retry.C:
			if !synced {
				sync()
			}
		case <-resync.C:
			sync()
		case <-check.C:
			probe()
		}
	}
}

// refreshAccounts recounts credentials + provider keys. It never contacts
// management after the key was rejected, and leaves the previous count on error.
func refreshAccounts(ctx context.Context, d *deps.Deps) {
	s := stateOf(d)
	s.mu.Lock()
	rejected := s.rejected
	s.mu.Unlock()
	if rejected {
		return
	}
	n, err := countAccounts(ctx, d)
	s.mu.Lock()
	defer s.mu.Unlock()
	switch {
	case err == nil:
		s.accounts = n
	case errors.Is(err, cliproxy.ErrUnauthorized):
		s.rejected, s.syncErr = true, MgmtRejected
	}
}

func countAccounts(ctx context.Context, d *deps.Deps) (int, error) {
	creds, err := d.AI.ListCredentials(ctx)
	if err != nil {
		return 0, err
	}
	n := len(creds)
	for _, kind := range []string{"claude", "codex", "gemini", "openai-compat"} {
		keys, err := d.AI.ListProviderKeys(ctx, kind)
		if err != nil {
			return 0, err
		}
		n += len(keys)
	}
	return n, nil
}
