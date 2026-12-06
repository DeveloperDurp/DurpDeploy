package handler

import (
	"log/slog"
	"net/http"

	"durpdeploy/views/pages"

	"github.com/a-h/templ"
)

// Documentation serves the help bundled with this DurpDeploy version.
func Documentation(w http.ResponseWriter, r *http.Request) {
	renderDocumentation(w, r, pages.Documentation())
}

func ArgoAPITokenGuide(w http.ResponseWriter, r *http.Request) {
	renderDocumentation(w, r, pages.ArgoAPITokenGuide())
}

func renderDocumentation(
	w http.ResponseWriter,
	r *http.Request,
	page templ.Component,
) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	if err := page.Render(r.Context(), w); err != nil {
		slog.Error("render documentation", "error", err)
	}
}
