// Package deps is a leaf package holding the shared server dependencies, so
// feature packages (auth, devices, ...) can take *deps.Deps without importing
// package server (which imports them to mount their routes).
package deps

import (
	"io/fs"
	"net/http"

	"github.com/johannSo/ai-head/internal/server/activity"
	"github.com/johannSo/ai-head/internal/server/crypto"
	"github.com/johannSo/ai-head/internal/server/events"
	"github.com/johannSo/ai-head/internal/server/settings"
	"github.com/johannSo/ai-head/internal/server/store"
)

// Config is the server configuration (aliased as server.Config).
type Config struct {
	Addr         string
	DataDir      string
	PublicURL    string
	SecretKeyHex string
	BinDir       string // dir with aihead-linux-{amd64,arm64} (AIHEAD_BIN_DIR, default /app/bin)
	DistFS       fs.FS  // built SPA root (contains index.html); may be nil
}

// Deps is shared by every feature package.
type Deps struct {
	Cfg       Config
	DB        *store.DB
	Box       crypto.Box
	PublicURL func(*http.Request) string
	Events    *events.Hub
	Activity  *activity.Log
	Settings  *settings.Store
}
