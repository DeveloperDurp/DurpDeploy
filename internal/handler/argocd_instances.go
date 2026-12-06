package handler

import (
	"database/sql"
	"errors"
	"net/http"

	"durpdeploy/internal/argocd"
	"durpdeploy/internal/repository"
	"durpdeploy/views/pages"
	"github.com/go-chi/chi/v5"
)

type ArgoInstanceHandler struct {
	repo *repository.Repository
}

func NewArgoInstanceHandler(repo *repository.Repository) *ArgoInstanceHandler {
	return &ArgoInstanceHandler{repo: repo}
}

func ArgoInstanceError(err error) (int, string) {
	var field *argocd.FieldError
	switch {
	case errors.As(err, &field):
		return http.StatusUnprocessableEntity, field.Message
	case errors.Is(err, sql.ErrNoRows):
		return http.StatusNotFound, "ArgoCD instance resource not found"
	case errors.Is(err, repository.ErrArgoInstanceAccess):
		return http.StatusUnprocessableEntity, repository.ErrArgoInstanceAccess.Error()
	case errors.Is(err, repository.ErrArgoInstanceInUse):
		return http.StatusConflict, repository.ErrArgoInstanceInUse.Error()
	case errors.Is(err, repository.ErrArgoInstanceCredentialChanged):
		return http.StatusConflict, repository.ErrArgoInstanceCredentialChanged.Error()
	case errors.Is(err, argocd.ErrCertificate):
		return http.StatusUnprocessableEntity, "ArgoCD certificate could not be verified. Check the instance's certificate trust."
	case IsUniqueViolation(err):
		return http.StatusConflict, "An ArgoCD instance resource already matches these settings"
	default:
		return ArgoError(err)
	}
}

func (h *ArgoInstanceHandler) List(w http.ResponseWriter, r *http.Request) {
	h.renderList(w, r, repository.ArgoInstanceInput{}, http.StatusOK,
		pages.ArgoInstanceFeedback{Success: argoInstanceSuccess(r)},
	)
}

func (h *ArgoInstanceHandler) renderList(
	w http.ResponseWriter, r *http.Request, input repository.ArgoInstanceInput,
	status int, feedback pages.ArgoInstanceFeedback,
) {
	instances, err := h.repo.ArgoInstances(r.Context())
	if err != nil {
		http.Error(w, "Cannot read ArgoCD instances", 500)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	if err := pages.ArgoInstances(instances, input, feedback).Render(r.Context(), w); err != nil {
		http.Error(w, "Cannot render ArgoCD instances", 500)
	}
}

func (h *ArgoInstanceHandler) Create(w http.ResponseWriter, r *http.Request) {
	input := repository.ArgoInstanceInput{
		Name:             r.PostFormValue("name"),
		URL:              r.PostFormValue("url"),
		TrustInvalidCert: r.PostFormValue("trust_invalid_cert") == "on",
		Token:            r.PostFormValue("token"),
	}
	instance, err := h.repo.CreateArgoInstance(r.Context(), input)
	if err != nil {
		status, feedback := argoInstanceFeedback("register", err)
		input.Token = ""
		h.renderList(w, r, input, status, feedback)
		return
	}
	http.Redirect(
		w,
		r,
		pages.ArgoInstancePath(instance.ID)+"?saved=registered",
		http.StatusSeeOther,
	)
}

func (h *ArgoInstanceHandler) Detail(w http.ResponseWriter, r *http.Request) {
	h.renderDetail(w, r, http.StatusOK,
		pages.ArgoInstanceFeedback{Success: argoInstanceSuccess(r)},
	)
}

func (h *ArgoInstanceHandler) renderDetail(
	w http.ResponseWriter, r *http.Request, status int,
	feedback pages.ArgoInstanceFeedback,
) {
	ctx := r.Context()
	detail, err := h.repo.ArgoInstance(ctx, chi.URLParam(r, "id"))
	if err != nil {
		code, text := ArgoInstanceError(err)
		http.Error(w, text, code)
		return
	}
	bindings, err := h.repo.Queries.CountArgoInstanceBindings(ctx, detail.ID)
	if err != nil {
		http.Error(w, "Cannot read ArgoCD target usage", 500)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	page := pages.ArgoInstanceDetail(detail, bindings > 0, feedback)
	if err := page.Render(ctx, w); err != nil {
		http.Error(w, "Cannot render ArgoCD instance", 500)
	}
}

func (h *ArgoInstanceHandler) Rename(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")
	err := h.repo.RenameArgoInstance(r.Context(), id, r.PostFormValue("name"))
	h.finish(w, r, pages.ArgoInstancePath(id), "rename", "renamed", err)
}

func (h *ArgoInstanceHandler) Delete(w http.ResponseWriter, r *http.Request) {
	err := h.repo.DeleteArgoInstance(r.Context(), chi.URLParam(r, "id"))
	h.finish(w, r, pages.ArgoInstancesPath, "delete", "deleted", err)
}

func (h *ArgoInstanceHandler) RotateCredential(
	w http.ResponseWriter, r *http.Request,
) {
	id := chi.URLParam(r, "id")
	err := h.repo.RotateArgoInstanceCredential(
		r.Context(),
		id,
		chi.URLParam(r, "credentialID"),
		r.PostFormValue("token"),
	)
	h.finish(w, r, pages.ArgoInstancePath(id),
		"rotate:"+chi.URLParam(r, "credentialID"), "token", err,
	)
}

func (h *ArgoInstanceHandler) finish(
	w http.ResponseWriter,
	r *http.Request,
	location, form, saved string,
	err error,
) {
	if err != nil {
		status, feedback := argoInstanceFeedback(form, err)
		if form == "rename" {
			feedback.Value = r.PostFormValue("name")
		}
		if form == "delete" && errors.Is(err, repository.ErrArgoInstanceInUse) {
			feedback.Message = "Unlink the project targets before deleting this instance."
		}
		h.renderDetail(
			w,
			r,
			status,
			feedback,
		)
		return
	}
	http.Redirect(w, r, location+"?saved="+saved, http.StatusSeeOther)
}

func argoInstanceFeedback(
	form string,
	err error,
) (int, pages.ArgoInstanceFeedback) {
	status, message := ArgoInstanceError(err)
	feedback := pages.ArgoInstanceFeedback{Form: form, Message: message}
	if form == "register" && errors.Is(err, argocd.ErrCertificate) {
		feedback.Message = "ArgoCD certificate could not be verified. Check the endpoint or select Trust invalid cert."
	}
	var field *argocd.FieldError
	if errors.As(err, &field) {
		feedback.Field = field.Field
	}
	return status, feedback
}

func argoInstanceSuccess(r *http.Request) string {
	switch r.URL.Query().Get("saved") {
	case "registered":
		return "ArgoCD instance registered."
	case "renamed":
		return "Instance name saved."
	case "token":
		return "ArgoCD token replaced."
	case "deleted":
		return "ArgoCD instance deleted."
	default:
		return ""
	}
}
