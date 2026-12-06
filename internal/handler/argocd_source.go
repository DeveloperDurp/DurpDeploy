package handler

import (
	"bytes"
	"net/http"
	"strings"
	"time"

	"durpdeploy/internal/db"
	"durpdeploy/internal/repository"
	"github.com/go-chi/chi/v5"
	"go.yaml.in/yaml/v3"
)

type ArgoSourceHandler struct{ repo *repository.Repository }

func NewArgoSourceHandler(repo *repository.Repository) *ArgoSourceHandler {
	return &ArgoSourceHandler{repo: repo}
}

func (h *ArgoSourceHandler) authorize(
	w http.ResponseWriter,
	r *http.Request,
) (db.ArgocdPackageSource, bool) {
	w.Header().Set("Cache-Control", "no-store")
	username, password, ok := r.BasicAuth()
	if ok {
		source, err := h.repo.AuthorizeArgoSource(
			r.Context(),
			chi.URLParam(r, "sourceKey"),
			username,
			password,
		)
		if err == nil {
			return source, true
		}
	}
	w.Header().Set("WWW-Authenticate", `Basic realm="ArgoCD source"`)
	http.Error(w, "Source authentication required", http.StatusUnauthorized)
	return db.ArgocdPackageSource{}, false
}

func (h *ArgoSourceHandler) Index(w http.ResponseWriter, r *http.Request) {
	source, ok := h.authorize(w, r)
	if !ok {
		return
	}
	rows, err := h.repo.Queries.ListPublishedArgoPackageBundles(
		r.Context(),
		source.SourceKey,
	)
	if err != nil || len(rows) > 1000 {
		http.Error(w, "Cannot read source index", 500)
		return
	}
	entries := map[string][]map[string]any{}
	for _, row := range rows {
		entries[row.ChartName] = append(entries[row.ChartName], map[string]any{
			"apiVersion": "v2", "name": row.ChartName, "version": row.ChartVersion, "type": "application",
			"digest": row.ChartSha256, "urls": []string{"charts/" + row.ChartName + "/" + row.ChartVersion + ".tgz"},
		})
	}
	encoded, err := yaml.Marshal(
		map[string]any{"apiVersion": "v1", "entries": entries},
	)
	if err != nil {
		http.Error(w, "Cannot encode source index", 500)
		return
	}
	w.Header().Set("Content-Type", "text/yaml; charset=utf-8")
	_, _ = w.Write(encoded)
}

func (h *ArgoSourceHandler) Chart(w http.ResponseWriter, r *http.Request) {
	source, ok := h.authorize(w, r)
	if !ok {
		return
	}
	version := chi.URLParam(r, "version")
	if !strings.HasSuffix(version, ".tgz") || len(version) > 128 {
		http.NotFound(w, r)
		return
	}
	data, err := h.repo.ArgoSourceChart(
		r.Context(),
		source,
		chi.URLParam(r, "chartName"),
		strings.TrimSuffix(version, ".tgz"),
	)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", "application/gzip")
	w.Header().
		Set("Content-Disposition", `attachment; filename="workloads.tgz"`)
	http.ServeContent(w, r, "workloads.tgz", time.Time{}, bytes.NewReader(data))
}
