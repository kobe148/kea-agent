// Package console serves the static UI embedded in the Kea binary. No API
// token or business data is interpolated into these public, static assets.
package console

import (
	"embed"
	"net/http"

	"github.com/kobe148/kea-agent/docs/assets"
)

//go:embed index.html app.css app.js ui.js lab.html lab.js
var files embed.FS

// Mount exposes an explicit allowlist. Never serve an operator directory,
// runtime configuration or a token file as static content.
func Mount(mux *http.ServeMux) {
	for _, asset := range []struct{ route, file, mime string }{
		{"/{$}", "index.html", "text/html; charset=utf-8"},
		{"/browser-lab", "lab.html", "text/html; charset=utf-8"},
		{"/lab.js", "lab.js", "text/javascript; charset=utf-8"},
		{"/app.js", "app.js", "text/javascript; charset=utf-8"},
		{"/ui.js", "ui.js", "text/javascript; charset=utf-8"},
		{"/app.css", "app.css", "text/css; charset=utf-8"},
		{"/kea.png", "kea.png", "image/png"},
	} {
		body := assets.Logo
		if asset.file != "kea.png" {
			var err error
			body, err = files.ReadFile(asset.file)
			if err != nil {
				panic(err)
			}
		}
		mux.HandleFunc("GET "+asset.route, func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Security-Policy", "default-src 'none'; script-src 'self'; style-src 'self'; img-src 'self'; connect-src 'self'; base-uri 'none'; frame-ancestors 'none'; form-action 'none'")
			w.Header().Set("X-Frame-Options", "DENY")
			w.Header().Set("X-Content-Type-Options", "nosniff")
			w.Header().Set("Referrer-Policy", "no-referrer")
			w.Header().Set("Cross-Origin-Resource-Policy", "same-origin")
			w.Header().Set("Cache-Control", "no-store")
			w.Header().Set("Content-Type", asset.mime)
			_, _ = w.Write(body)
		})
	}
}
