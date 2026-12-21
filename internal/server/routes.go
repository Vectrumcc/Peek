package server

import (
	"net/http"

	"github.com/go-chi/chi/v5"

	"github.com/johannSo/Peek/internal/server/activity"
	"github.com/johannSo/Peek/internal/server/agent"
	"github.com/johannSo/Peek/internal/server/aiproxy"
	"github.com/johannSo/Peek/internal/server/assign"
	"github.com/johannSo/Peek/internal/server/auth"
	"github.com/johannSo/Peek/internal/server/dashboard"
	"github.com/johannSo/Peek/internal/server/deps"
	"github.com/johannSo/Peek/internal/server/devices"
	"github.com/johannSo/Peek/internal/server/httpx"
	"github.com/johannSo/Peek/internal/server/install"
	"github.com/johannSo/Peek/internal/server/mcpgw"
	"github.com/johannSo/Peek/internal/server/settings"
	"github.com/johannSo/Peek/internal/server/skills"
	"github.com/johannSo/Peek/internal/version"
)

// Layout: feature packages import only internal/server/deps (never package
// server) and expose Mount(r chi.Router, d *deps.Deps). server imports them
// and decides which router group each is mounted on.
func buildRouter(d *deps.Deps, authSvc *auth.Service, mcpMgr *mcpgw.Manager, gw *mcpgw.Gateway) http.Handler {
	r := chi.NewRouter()

	r.Group(func(pub chi.Router) {
		pub.Get("/api/version", func(w http.ResponseWriter, _ *http.Request) {
			httpx.JSON(w, 200, map[string]string{"version": version.Version})
		})
		auth.MountPublic(pub, d, authSvc)
		devices.MountPublic(pub, d)              // /api/device/code, /api/device/token
		install.Mount(pub, d)                    // /install.sh, /dl/*
		mcpgw.MountOAuthCallback(pub, d, mcpMgr) // /api/mcp/oauth/callback (the provider redirects the browser here)
	})

	r.Group(func(s chi.Router) {
		s.Use(auth.RequireSession(authSvc), auth.CSRF)
		auth.MountSession(s, d, authSvc)
		devices.MountSession(s, d)
		activity.MountSession(s, d.Activity)
		assign.Mount(s, d) // profiles, matrices, assignments
		skills.Mount(s, d)
		mcpgw.Mount(s, d, mcpMgr)
		mcpgw.MountClients(s, d, gw)
		aiproxy.Mount(s, d) // sidecar admin, keys, prices, usage
		dashboard.Mount(s, d)
		settings.Mount(s, d.Settings, d.PublicURL, d.Events.NotifyAll)
	})

	// Device-bearer (agent) group: bearer peek_dev_ token, no cookie/CSRF.
	r.Group(func(a chi.Router) {
		a.Use(auth.RequireDevice(d))
		agent.Mount(a, d)
	})

	// MCP gateway: its own bearer auth (peek_mcp_ / peek_cli_), no cookie/CSRF.
	r.Handle("/mcp", gw)
	r.Handle("/mcp/", gw)

	// AI proxy: its own key auth (peek_key_ via Bearer or x-api-key), no cookie/CSRF.
	aiproxy.MountProxy(r, d)

	r.NotFound(spaHandler(d.Cfg.DistFS))
	return r
}
