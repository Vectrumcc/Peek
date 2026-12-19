// Package install serves the CLI installer script and CLI binary downloads.
package install

import (
	"bytes"
	_ "embed"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"text/template"

	"github.com/go-chi/chi/v5"

	"github.com/johannSo/ai-head/internal/server/deps"
	"github.com/johannSo/ai-head/internal/server/httpx"
)

//go:embed install.sh.tmpl
var scriptSrc string

var scriptTmpl = template.Must(template.New("install.sh").Funcs(template.FuncMap{
	"shquote": func(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" },
}).Parse(scriptSrc))

// Script renders the installer for the given hub URL.
func Script(hubURL string) ([]byte, error) {
	var b bytes.Buffer
	if err := scriptTmpl.Execute(&b, struct{ HubURL string }{hubURL}); err != nil {
		return nil, err
	}
	return b.Bytes(), nil
}

// InstallCommand is the one-liner shown in the UI.
func InstallCommand(hubURL string) string {
	return "curl -fsSL " + hubURL + "/install.sh | sh -s -- --login"
}

// Mount registers the public GET /install.sh and GET /dl/{name}.
func Mount(r chi.Router, d *deps.Deps) {
	r.Get("/install.sh", func(w http.ResponseWriter, req *http.Request) {
		b, err := Script(d.PublicURL(req))
		if err != nil {
			httpx.Error(w, 500, "internal error")
			return
		}
		w.Header().Set("Content-Type", "text/x-shellscript; charset=utf-8")
		_, _ = w.Write(b)
	})
	binDir := d.Cfg.BinDir
	if binDir == "" {
		binDir = "/app/bin"
	}
	r.Get("/dl/{name}", func(w http.ResponseWriter, req *http.Request) {
		name := chi.URLParam(req, "name")
		if name != "aihead-linux-amd64" && name != "aihead-linux-arm64" {
			http.NotFound(w, req)
			return
		}
		f, err := os.Open(filepath.Join(binDir, name))
		if err != nil {
			http.NotFound(w, req)
			return
		}
		defer f.Close()
		st, err := f.Stat()
		if err != nil || st.IsDir() {
			http.NotFound(w, req)
			return
		}
		w.Header().Set("Content-Type", "application/octet-stream")
		w.Header().Set("Content-Disposition", `attachment; filename="`+name+`"`)
		http.ServeContent(w, req, name, st.ModTime(), f)
	})
}
