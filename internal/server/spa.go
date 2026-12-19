package server

import (
	"io/fs"
	"net/http"
	"path"
	"strings"

	"github.com/johannSo/ai-head/internal/server/httpx"
)

const noUI = `<!doctype html><meta charset="utf-8"><title>ai-head</title>
<body style="font-family:sans-serif;padding:2rem"><h1>UI not built</h1><p>UI not built — run <code>make web</code></p></body>`

func isAPIPath(p string) bool {
	for _, pre := range []string{"/api", "/v1", "/mcp", "/dl"} {
		if p == pre || strings.HasPrefix(p, pre+"/") {
			return true
		}
	}
	return false
}

// spaHandler serves static assets from dist and falls back to index.html.
func spaHandler(dist fs.FS) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		p := r.URL.Path
		if isAPIPath(p) {
			httpx.Error(w, http.StatusNotFound, "not found")
			return
		}
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			httpx.Error(w, http.StatusNotFound, "not found")
			return
		}
		if dist != nil {
			name := strings.TrimPrefix(path.Clean("/"+p), "/")
			if name != "" && name != "index.html" {
				if st, err := fs.Stat(dist, name); err == nil && !st.IsDir() {
					if strings.HasPrefix(name, "assets/") {
						w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
					}
					http.ServeFileFS(w, r, dist, name)
					return
				}
			}
			if b, err := fs.ReadFile(dist, "index.html"); err == nil {
				w.Header().Set("Content-Type", "text/html; charset=utf-8")
				w.Header().Set("Cache-Control", "no-cache")
				w.Write(b)
				return
			}
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.WriteHeader(http.StatusOK)
		w.Write([]byte(noUI))
	}
}
