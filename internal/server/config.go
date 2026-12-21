package server

import (
	"log"
	"os"
	"path/filepath"

	"github.com/johannSo/Peek/internal/server/deps"
)

// Config is the server configuration.
type Config = deps.Config

func getenv(k, def string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return def
}

// ConfigFromEnv reads PEEK_ADDR, PEEK_DATA, PEEK_PUBLIC_URL,
// PEEK_SECRET_KEY, PEEK_BIN_DIR, PEEK_TRUSTED_PROXIES,
// PEEK_CLIPROXY_URL and PEEK_CLIPROXY_DIR (default $PEEK_DATA/cliproxy).
func ConfigFromEnv() Config {
	proxies, bad := deps.ParseTrustedProxies(os.Getenv("PEEK_TRUSTED_PROXIES"))
	for _, b := range bad {
		log.Printf("PEEK_TRUSTED_PROXIES: ignoring invalid entry %q", b)
	}
	dataDir := getenv("PEEK_DATA", "/data")
	return Config{
		TrustedProxies: proxies,
		Addr:           getenv("PEEK_ADDR", ":8080"),
		DataDir:        dataDir,
		CLIProxyURL:    os.Getenv("PEEK_CLIPROXY_URL"),
		CLIProxyDir:    getenv("PEEK_CLIPROXY_DIR", filepath.Join(dataDir, "cliproxy")),
		PublicURL:      os.Getenv("PEEK_PUBLIC_URL"),
		SecretKeyHex:   os.Getenv("PEEK_SECRET_KEY"),
		BinDir:         getenv("PEEK_BIN_DIR", "/app/bin"),
		Logf:           log.Printf,
	}
}
