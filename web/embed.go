package webui

import (
	"bytes"
	"embed"
	"net/http"
	"path"
	"strings"
	"time"
)

//go:embed all:dist
var files embed.FS

func Handler() http.Handler {
	index, err := files.ReadFile("dist/index.html")
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			w.Header().Set("Allow", "GET, HEAD")
			http.Error(w, "Method Not Allowed", http.StatusMethodNotAllowed)
			return
		}

		name := path.Clean(r.URL.Path)
		if name != "/" && name != "/index.html" && !strings.HasPrefix(path.Base(name), ".") {
			if asset, err := files.ReadFile("dist" + name); err == nil {
				http.ServeContent(w, r, path.Base(name), time.Time{}, bytes.NewReader(asset))
				return
			}
		}
		if name == "/assets" || strings.HasPrefix(name, "/assets/") {
			http.NotFound(w, r)
			return
		}
		if err != nil {
			http.Error(w, "Breaker console is unavailable. Run npm --prefix web run build, then rebuild Breaker.", http.StatusServiceUnavailable)
			return
		}

		w.Header().Set("Cache-Control", "no-cache")
		http.ServeContent(w, r, "index.html", time.Time{}, bytes.NewReader(index))
	})
}
