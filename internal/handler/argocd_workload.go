package handler

import (
	"net/http"
	"net/url"

	"durpdeploy/internal/argocd"
	"durpdeploy/internal/auth"
	"durpdeploy/views/pages"

	"github.com/go-chi/chi/v5"
)

func ArgoComponentKey(query url.Values) argocd.ComponentKey {
	return argocd.ComponentKey{
		Group: query.Get("group"), Kind: query.Get("kind"),
		Name: query.Get("name"),
	}
}

func (h *ArgoHandler) Component(w http.ResponseWriter, r *http.Request) {
	project, ok := h.project(w, r)
	if !ok {
		return
	}
	query := r.URL.Query()
	environmentID, ok := argoWebEnvironment(w, query.Get("environment_id"))
	if !ok {
		return
	}
	key := ArgoComponentKey(query)
	data, err := h.repo.ReadArgoComponent(
		r.Context(), project.ID, environmentID, key,
	)
	message := ""
	if err != nil {
		code, detail := ArgoError(err)
		message = detail
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.WriteHeader(code)
	}
	page := pages.ArgoComponentPage(project, data, key, message, r.URL.Path)
	if err := page.Render(r.Context(), w); err != nil {
		http.Error(w, "Cannot render component details", 500)
	}
}

func (h *ArgoHandler) Manifest(w http.ResponseWriter, r *http.Request) {
	project, ok := h.project(w, r)
	if !ok {
		return
	}
	if !auth.CanAuthor(r.Context()) {
		auth.RenderUnauthorized(w, r)
		return
	}
	query := r.URL.Query()
	environmentID, ok := argoWebEnvironment(w, query.Get("environment_id"))
	if !ok {
		return
	}
	key := ArgoComponentKey(query)
	view := query.Get("view")
	if view != "live" && view != "desired" {
		view = "diff"
	}
	data, err := h.repo.ReadArgoComponentManifest(
		r.Context(), project.ID, environmentID, key,
	)
	message := ""
	if err != nil {
		code, detail := ArgoError(err)
		message = detail
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.WriteHeader(code)
	}
	page := pages.ArgoManifestPage(
		project,
		data,
		key,
		view,
		message,
		r.URL.Path,
	)
	if err := page.Render(r.Context(), w); err != nil {
		http.Error(w, "Cannot render YAML comparison", 500)
	}
}

func (h *ArgoHandler) Workload(w http.ResponseWriter, r *http.Request) {
	project, ok := h.project(w, r)
	if !ok {
		return
	}
	environmentID, ok := argoWebEnvironment(
		w,
		r.URL.Query().Get("environment_id"),
	)
	if !ok {
		return
	}
	name := chi.URLParam(r, "resourceName")
	data, err := h.repo.ReadArgoDeployment(
		r.Context(), project.ID, environmentID, name,
	)
	message := ""
	if err != nil {
		code, detail := ArgoError(err)
		message = detail
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.WriteHeader(code)
	}
	page := pages.ArgoWorkloadPage(project, data, name, message, r.URL.Path)
	if err := page.Render(r.Context(), w); err != nil {
		http.Error(w, "Cannot render Deployment details", 500)
	}
}
