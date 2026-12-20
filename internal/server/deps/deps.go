// Package deps is a leaf package holding the shared server dependencies, so
// feature packages (auth, devices, ...) can take *deps.Deps without importing
// package server (which imports them to mount their routes).
package deps

import (
	"io/fs"
	"net/http"
	"net/netip"
	"strings"

	"github.com/johannSo/ai-head/internal/server/activity"
	"github.com/johannSo/ai-head/internal/server/cliproxy"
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
	// TrustedProxies (AIHEAD_TRUSTED_PROXIES): reverse proxies whose
	// X-Forwarded-For is believed when deriving the client IP.
	TrustedProxies []netip.Prefix
	// CLIProxyURL (AIHEAD_CLIPROXY_URL) is the sidecar base URL; empty = not configured.
	CLIProxyURL string
	// CLIProxyDir (AIHEAD_CLIPROXY_DIR) holds the sidecar's config.yaml and auths/.
	CLIProxyDir string
	// Logf receives operator-facing startup messages such as the first-run
	// setup code. nil discards them (tests); ConfigFromEnv sets log.Printf.
	Logf func(format string, args ...any)
}

// ParseTrustedProxies reads a comma-separated list of CIDRs and/or IPs.
// Invalid entries are returned in bad and skipped.
func ParseTrustedProxies(s string) (out []netip.Prefix, bad []string) {
	for _, f := range strings.Split(s, ",") {
		f = strings.TrimSpace(f)
		if f == "" {
			continue
		}
		if p, err := netip.ParsePrefix(f); err == nil {
			out = append(out, p.Masked())
		} else if a, err := netip.ParseAddr(f); err == nil {
			out = append(out, netip.PrefixFrom(a.Unmap(), a.Unmap().BitLen()))
		} else {
			bad = append(bad, f)
		}
	}
	return out, bad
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
	// AI is the CLIProxyAPI sidecar client; nil when AIHEAD_CLIPROXY_URL is unset.
	AI *cliproxy.Client
}
