package webui

import (
	_ "embed"
	"net/http"
)

//go:embed static/index.html
var indexHTML []byte

//go:embed static/panel.css
var panelCSS []byte

//go:embed static/panel.js
var panelJS []byte

//go:embed static/geo.css
var geoCSS []byte

//go:embed static/geo.js
var geoJS []byte

func registerPanelAssets(mux *http.ServeMux) {
	serve := func(path, contentType string, data []byte) {
		mux.HandleFunc(path, func(w http.ResponseWriter, r *http.Request) {
			if r.Method != http.MethodGet && r.Method != http.MethodHead {
				w.Header().Set("Allow", "GET, HEAD")
				w.WriteHeader(http.StatusMethodNotAllowed)
				return
			}
			w.Header().Set("Content-Type", contentType+"; charset=utf-8")
			w.Header().Set("Cache-Control", "no-cache")
			w.Header().Set("X-Content-Type-Options", "nosniff")
			_, _ = w.Write(data)
		})
	}
	serve("/panel.css", "text/css", panelCSS)
	serve("/panel.js", "text/javascript", panelJS)
	serve("/geo.css", "text/css", geoCSS)
	serve("/geo.js", "text/javascript", geoJS)
}
