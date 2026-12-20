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
	"time"

	"github.com/johannSo/ai-head/internal/server/activity"
	"github.com/johannSo/ai-head/internal/server/aiproxy"
	"github.com/johannSo/ai-head/internal/server/auth"
	"github.com/johannSo/ai-head/internal/server/cliproxy"
	"github.com/johannSo/ai-head/internal/server/crypto"
	"github.com/johannSo/ai-head/internal/server/deps"
	"github.com/johannSo/ai-head/internal/server/events"
	"github.com/johannSo/ai-head/internal/server/mcpgw"
	"github.com/johannSo/ai-head/internal/server/settings"
	"github.com/johannSo/ai-head/internal/server/skills"
	"github.com/johannSo/ai-head/internal/server/store"
)

type Server struct {
	*deps.Deps
	MCP     *mcpgw.Manager // upstream MCP connections, shared by UI routes and gateway
	Gateway *mcpgw.Gateway // /mcp endpoint
	handler http.Handler
}

// New opens the store, loads the secret key and builds the router.
func New(cfg Config) (*Server, error) {
	if err := os.MkdirAll(cfg.DataDir, 0o700); err != nil {
		return nil, err
	}
	key, err := crypto.LoadOrCreateKey(cfg.DataDir, cfg.SecretKeyHex)
	if err != nil {
		return nil, err
	}
	db, err := store.Open(filepath.Join(cfg.DataDir, "aihead.db"))
	if err != nil {
		return nil, err
	}
	d := &deps.Deps{Cfg: cfg, DB: db, Box: crypto.Box{Key: key},
		Events: events.New(), Activity: activity.New(db), Settings: settings.New(db)}
	d.PublicURL = func(r *http.Request) string { return d.Settings.ResolvePublicURL(cfg.PublicURL, r) }
	if err := skills.NewService(d).MigrateGitCredentials(context.Background()); err != nil {
		db.SQL.Close()
		return nil, fmt.Errorf("migrate git credentials: %w", err)
	}
	setupSidecar(d)
	if code, err := auth.ServiceFor(d).InitSetupCode(context.Background()); err != nil {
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
		log.Printf("first-run setup code: %s (enter it at %s/setup)", code, strings.TrimRight(where, "/"))
	}
	m := mcpgw.NewManager(d)
	gw := mcpgw.NewGateway(d, m)
	return &Server{Deps: d, MCP: m, Gateway: gw, handler: buildRouter(d, m, gw)}, nil
}

func (s *Server) Handler() http.Handler { return s.handler }

// SetupCode is the first-run setup code ("" once the owner exists).
func (s *Server) SetupCode() string { return auth.ServiceFor(s.Deps).SetupCode() }

// setupSidecar prepares the CLIProxyAPI sidecar when AIHEAD_CLIPROXY_URL is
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

// Run listens on Cfg.Addr and serves until ctx is cancelled; see Serve.
func (s *Server) Run(ctx context.Context) error {
	ln, err := net.Listen("tcp", s.Cfg.Addr)
	if err != nil {
		s.MCP.Close()
		s.DB.SQL.Close()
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
	defer s.DB.SQL.Close()
	defer s.MCP.Close() // before the DB closes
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
