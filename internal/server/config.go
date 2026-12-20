package server

import (
	"log"
	"os"

	"github.com/johannSo/ai-head/internal/server/deps"
)

// Config is the server configuration.
type Config = deps.Config

func getenv(k, def string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return def
}

// ConfigFromEnv reads AIHEAD_ADDR, AIHEAD_DATA, AIHEAD_PUBLIC_URL,
// AIHEAD_SECRET_KEY, AIHEAD_BIN_DIR and AIHEAD_TRUSTED_PROXIES.
func ConfigFromEnv() Config {
	proxies, bad := deps.ParseTrustedProxies(os.Getenv("AIHEAD_TRUSTED_PROXIES"))
	for _, b := range bad {
		log.Printf("AIHEAD_TRUSTED_PROXIES: ignoring invalid entry %q", b)
	}
	return Config{
		TrustedProxies: proxies,
		Addr:           getenv("AIHEAD_ADDR", ":8080"),
		DataDir:        getenv("AIHEAD_DATA", "/data"),
		PublicURL:      os.Getenv("AIHEAD_PUBLIC_URL"),
		SecretKeyHex:   os.Getenv("AIHEAD_SECRET_KEY"),
		BinDir:         getenv("AIHEAD_BIN_DIR", "/app/bin"),
	}
}
