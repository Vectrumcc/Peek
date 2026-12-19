// Package web embeds the built SPA (web/dist).
package web

import "embed"

// Dist holds the Vite build output; run `make web` to populate it.
//
//go:embed all:dist
var Dist embed.FS
