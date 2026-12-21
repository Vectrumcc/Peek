// Package server wires config, storage and routes into an http.Server.
package server

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/johannSo/Peek/internal/server/activity"
	"github.com/johannSo/Peek/internal/server/aiproxy"
	"github.com/johannSo/Peek/internal/server/auth"
	"github.com/johannSo/Peek/internal/server/cliproxy"
	"github.com/johannSo/Peek/internal/server/crypto"
	"github.com/johannSo/Peek/internal/server/deps"
	"github.com/johannSo/Peek/internal/server/events"
	"github.com/johannSo/Peek/internal/server/mcpgw"
	"github.com/johannSo/Peek/internal/server/settings"
	"github.com/johannSo/Peek/internal/server/skills"
	"github.com/johannSo/Peek/internal/server/store"
)

type Server struct {
	*deps.Deps
	Auth    *auth.Service
	MCP     *mcpgw.Manager // upstream MCP connections, shared by UI routes and gateway
	Gateway *mcpgw.Gateway // /mcp endpoint
	handler http.Handler

	closeOnce sync.Once
}

// New opens the store, loads the secret key and builds the router.
func New(cfg Config) (*Server, error) {
	if cfg.PublicURL != "" && !settings.ValidPublicURL(cfg.PublicURL) {
		return nil, fmt.Errorf("PEEK_PUBLIC_URL %q: must be an absolute http(s) URL without a path or query", cfg.PublicURL)
	}
	if err := os.MkdirAll(cfg.DataDir, 0o700); err != nil {
		return nil, err
	}
	key, err := crypto.LoadOrCreateKey(cfg.DataDir, cfg.SecretKeyHex)
	if err != nil {
		return nil, err
	}
	if err := renameLegacyDB(cfg.DataDir); err != nil {
		return nil, fmt.Errorf("rename database: %w", err)
	}
	db, err := store.Open(filepath.Join(cfg.DataDir, DBFile))
	if err != nil {
		return nil, err
	}
	d := &deps.Deps{Cfg: cfg, DB: db, Box: crypto.Box{Key: key},
		Events: events.New(), Activity: activity.New(db), Settings: settings.New(db)}
	d.PublicURL = func(r *http.Request) string {
		return d.Settings.ResolvePublicURL(cfg.PublicURL, r, deps.RequestIsHTTPS(r, cfg.TrustedProxies))
	}
	if err := skills.NewService(d).MigrateGitCredentials(context.Background()); err != nil {
		db.SQL.Close()
		return nil, fmt.Errorf("migrate git credentials: %w", err)
	}
	setupSidecar(d)
	authSvc := auth.NewService(db)
	if code, err := authSvc.InitSetupCode(context.Background()); err != nil {
		db.SQL.Close()
		return nil, fmt.Errorf("setup code: %w", err)
	} else if code != "" {
		where := cfg.PublicURL
		if where == "" {
			where = cfg.Addr
			if strings.HasPrefix(where, ":") {
				where = "localhost" + where
			}
			where = "http://" + where
		}
		if cfg.Logf != nil {
			cfg.Logf("first-run setup code: %s (enter it at %s/setup)", code, strings.TrimRight(where, "/"))
		}
	}
	m := mcpgw.NewManager(d)
	gw := mcpgw.NewGateway(d, m)
	return &Server{Deps: d, Auth: authSvc, MCP: m, Gateway: gw, handler: buildRouter(d, authSvc, m, gw)}, nil
}

func (s *Server) Handler() http.Handler { return s.handler }

// SetupCode is the first-run setup code ("" once the owner exists).
func (s *Server) SetupCode() string { return s.Auth.SetupCode() }

// setupSidecar prepares the CLIProxyAPI sidecar when PEEK_CLIPROXY_URL is
// set: stored secrets, config.yaml (first start only) and the management
// client. It never contacts the sidecar; a failure leaves d.AI nil so /v1
// answers 503 instead of stopping the hub.
func setupSidecar(d *deps.Deps) {
	if d.Cfg.CLIProxyURL == "" {
		return
	}
	ctx := context.Background()
	mgmt, err := cliproxy.Secret(ctx, d.DB, d.Box, "management_key")
	if err != nil {
		log.Printf("cliproxy: management key: %v", err)
		aiproxy.SetSetupError(d, "sidecar setup failed: management key: "+err.Error())
		return
	}
	internal, err := cliproxy.Secret(ctx, d.DB, d.Box, "internal_key")
	if err != nil {
		log.Printf("cliproxy: internal key: %v", err)
		aiproxy.SetSetupError(d, "sidecar setup failed: internal key: "+err.Error())
		return
	}
	if _, err := cliproxy.WriteConfigIfMissing(d.Cfg.CLIProxyDir, mgmt, internal); err != nil {
		log.Printf("cliproxy: write config in %s: %v", d.Cfg.CLIProxyDir, err)
		aiproxy.SetSetupError(d, "sidecar setup failed: write config: "+err.Error())
		return
	}
	d.AI = cliproxy.New(d.Cfg.CLIProxyURL, mgmt, nil)
}

// Close stops the MCP manager and closes the database New opened; only the
// first call does anything, so Run/Serve and callers can all defer it.
func (s *Server) Close() {
	s.closeOnce.Do(func() {
		s.MCP.Close() // before the DB closes
		s.DB.SQL.Close()
	})
}

// Run listens on Cfg.Addr and serves until ctx is cancelled; see Serve.
func (s *Server) Run(ctx context.Context) error {
	ln, err := net.Listen("tcp", s.Cfg.Addr)
	if err != nil {
		s.Close()
		return err
	}
	return s.Serve(ctx, ln)
}

// Serve serves on ln until ctx is cancelled, then shuts down gracefully and
// closes the DB. Long-lived streams are ended on shutdown, so a clean stop
// returns nil promptly even with connected devices.
func (s *Server) Serve(ctx context.Context, ln net.Listener) error {
	srv := &http.Server{Handler: s.handler, ReadHeaderTimeout: 10 * time.Second}
	srv.RegisterOnShutdown(s.Gateway.Close) // end gateway SSE streams so Shutdown can finish
	srv.RegisterOnShutdown(s.Events.Close)  // end device event streams
	errc := make(chan error, 1)
	go func() { errc <- srv.Serve(ln) }()
	defer s.Close()
	pctx, stopPrune := context.WithCancel(ctx)
	pruned := make(chan struct{})
	go func() { defer close(pruned); s.Activity.RunPruner(pctx) }()
	refreshed := make(chan struct{})
	go func() { defer close(refreshed); skills.NewRefresher(s.Deps).Run(pctx) }()
	synced := make(chan struct{})
	go func() { defer close(synced); aiproxy.RunSync(pctx, s.Deps) }() // no-op when s.AI == nil
	usaged := make(chan struct{})
	go func() { defer close(usaged); aiproxy.RunUsage(pctx, s.Deps) }() // no-op when s.AI == nil
	defer func() { stopPrune(); <-pruned; <-refreshed; <-synced; <-usaged }()
	select {
	case err := <-errc:
		return err
	case <-ctx.Done():
	}
	sctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := srv.Shutdown(sctx); err != nil && !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}

// DBFile is the hub database inside the data directory.
const DBFile = "peek.db"

// renameLegacyDB moves a database from before the rename to Peek (aihead.db,
// with its -wal and -shm files) to DBFile, unless DBFile already exists.
func renameLegacyDB(dir string) error {
	if _, err := os.Stat(filepath.Join(dir, DBFile)); err == nil {
		return nil
	}
	if _, err := os.Stat(filepath.Join(dir, "aihead.db")); err != nil {
		return nil
	}
	for _, suffix := range []string{"-wal", "-shm", ""} { // the main file last: a half-done move retries
		from, to := filepath.Join(dir, "aihead.db"+suffix), filepath.Join(dir, DBFile+suffix)
		if err := os.Rename(from, to); err != nil && !os.IsNotExist(err) {
			return err
		}
	}
	return nil
}
