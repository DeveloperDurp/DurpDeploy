package static

import (
	"crypto/sha256"
	"embed"
	"fmt"
	"io/fs"
	"net/http"
	"path"
	"strings"
)

//go:embed js css icons swagger-ui
var Assets embed.FS

var versions = map[string]string{
	"css/tailwind.min.css":       assetVersion("css/tailwind.min.css"),
	"js/app.bundle.js":           assetVersion("js/app.bundle.js"),
	"js/charts.bundle.js":        assetVersion("js/charts.bundle.js"),
	"icons/agent-mark.png":       assetVersion("icons/agent-mark.png"),
	"icons/apple-touch-icon.png": assetVersion("icons/apple-touch-icon.png"),
	"icons/brand-mark.png":       assetVersion("icons/brand-mark.png"),
	"icons/favicon-32.png":       assetVersion("icons/favicon-32.png"),
	"icons/favicon-64.png":       assetVersion("icons/favicon-64.png"),
	"icons/favicon.ico":          assetVersion("icons/favicon.ico"),
	"icons/icon-192.png":         assetVersion("icons/icon-192.png"),
	"icons/mascot-404.png":       assetVersion("icons/mascot-404.png"),
	"icons/mascot-approval.png":  assetVersion("icons/mascot-approval.png"),
	"icons/mascot-deploying.png": assetVersion("icons/mascot-deploying.png"),
	"icons/mascot-docs.png":      assetVersion("icons/mascot-docs.png"),
	"icons/mascot-error.png":     assetVersion("icons/mascot-error.png"),
	"icons/mascot-hero.png":      assetVersion("icons/mascot-hero.png"),
	"icons/mascot-locked.png":    assetVersion("icons/mascot-locked.png"),
	"icons/mascot-offline.png":   assetVersion("icons/mascot-offline.png"),
	"icons/mascot-rocket.png":    assetVersion("icons/mascot-rocket.png"),
	"icons/mascot-rollback.png":  assetVersion("icons/mascot-rollback.png"),
	"icons/mascot-sleeping.png":  assetVersion("icons/mascot-sleeping.png"),
}

func assetVersion(name string) string {
	content, err := Assets.ReadFile(name)
	if err != nil {
		// Leave a missing asset uncached; FileServer reports the missing file.
		return ""
	}
	return fmt.Sprintf("%x", sha256.Sum256(content))
}

func URL(name string) string {
	path := "/static/" + name
	if version := versions[name]; version != "" {
		path += "?v=" + version
	}
	return path
}

func Handler() http.Handler {
	const cacheControlHeader = "Cache-Control"

	files := http.FileServer(http.FS(Assets))
	return http.StripPrefix(
		"/static/",
		http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			name := strings.TrimPrefix(path.Clean("/"+r.URL.Path), "/")
			if name == "" {
				name = "."
			}
			if info, err := fs.Stat(Assets, name); err == nil && info.IsDir() {
				http.NotFound(w, r)
				return
			}
			if version := versions[strings.TrimPrefix(r.URL.Path, "/")]; version != "" {
				w.Header().Set(cacheControlHeader, "no-cache")
				w.Header().Set("ETag", `"`+version+`"`)
				if requested := r.URL.Query().Get("v"); requested != "" {
					if requested != version {
						w.Header().Set(cacheControlHeader, "no-store")
						http.NotFound(w, r)
						return
					}
					w.Header().
						Set(cacheControlHeader, "public, max-age=31536000, immutable")
				}
			}
			files.ServeHTTP(w, r)
		}),
	)
}
