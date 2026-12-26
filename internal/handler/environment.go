package handler

import (
	"database/sql"
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"durpdeploy/internal/auth"
	"github.com/go-chi/chi/v5"

	"durpdeploy/internal/db"
	"durpdeploy/internal/repository"
	"durpdeploy/views/pages"
)

const (
	environmentsContentTarget      = "#environments-content"
	invalidEnvironmentIDMessage    = "invalid id"
	environmentNameRequiredMessage = "Name is required"
	environmentNameTakenMessage    = "An environment with this name already exists"
)

type EnvironmentHandler struct {
	Repo *repository.Repository
}

func NewEnvironmentHandler(repo *repository.Repository) *EnvironmentHandler {
	return &EnvironmentHandler{Repo: repo}
}

func (h *EnvironmentHandler) ListEnvironments(
	w http.ResponseWriter,
	r *http.Request,
) {
	query, err := ParseListQuery(r.URL.Query())
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	h.renderEnvironmentList(w, r, query, false)
}

func (h *EnvironmentHandler) renderEnvironmentList(
	w http.ResponseWriter,
	r *http.Request,
	query string,
	fragment bool,
) {
	envs, err := h.Repo.Queries.ListEnvironments(r.Context())
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	envs = FilterEnvironmentNames(envs, query)
	page := pages.EnvironmentsList(envs, r.URL.Path, query)
	if fragment {
		page = pages.EnvironmentsListContent(envs, query)
	}
	if err := page.Render(r.Context(), w); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
	}
}

func environmentListQuery(r *http.Request) string {
	current, err := url.Parse(r.Header.Get("HX-Current-URL"))
	if err != nil || current.Path != "/environments" {
		return ""
	}
	query, _ := ParseListQuery(current.Query())
	return query
}

func (h *EnvironmentHandler) NewEnvironment(
	w http.ResponseWriter,
	r *http.Request,
) {
	if isFragmentRequest(r) {
		if err := pages.EnvironmentFormFragment(&db.Environment{}, true, "", argoEnvironmentProjectID(r)).
			Render(r.Context(), w); err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
		}
	} else {
		if err := pages.EnvironmentForm(&db.Environment{}, true, "", r.URL.Path, argoEnvironmentProjectID(r)).
			Render(r.Context(), w); err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
		}
	}
}

func (h *EnvironmentHandler) CreateEnvironment(
	w http.ResponseWriter,
	r *http.Request,
) {
	if err := r.ParseForm(); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}

	name := strings.TrimSpace(r.FormValue("name"))
	if name == "" {
		WriteFormError(
			w,
			r,
			pages.EnvironmentFormFragment(
				&db.Environment{},
				true,
				environmentNameRequiredMessage,
				argoEnvironmentProjectID(r),
			),
			pages.EnvironmentForm(
				&db.Environment{},
				true,
				environmentNameRequiredMessage,
				r.URL.Path,
				argoEnvironmentProjectID(r),
			),
		)
		return
	}

	if !environmentVerificationAllowed(w, r) {
		return
	}
	check, err := environmentVerificationForm(r)
	if err != nil {
		environmentVerificationError(w, r, 0, true)
		return
	}
	params := db.CreateEnvironmentParams{
		Name:                       name,
		VerificationType:           string(check.Kind),
		VerificationTarget:         check.Target,
		VerificationTimeoutSeconds: check.TimeoutSeconds,
		Description: sql.NullString{
			String: r.FormValue("description"),
			Valid:  r.FormValue("description") != "",
		},
		Tags: sql.NullString{
			String: r.FormValue("tags"),
			Valid:  r.FormValue("tags") != "",
		},
	}

	created, err := h.Repo.CreateEnvironment(r.Context(), params)
	if err != nil {
		if IsUniqueViolation(err) {
			env := &db.Environment{
				Name:                       name,
				Description:                params.Description,
				Tags:                       params.Tags,
				VerificationType:           params.VerificationType,
				VerificationTarget:         params.VerificationTarget,
				VerificationTimeoutSeconds: params.VerificationTimeoutSeconds,
			}
			WriteFormError(
				w,
				r,
				pages.EnvironmentFormFragment(
					env,
					true,
					environmentNameTakenMessage,
					argoEnvironmentProjectID(r),
				),
				pages.EnvironmentForm(
					env,
					true,
					environmentNameTakenMessage,
					r.URL.Path,
					argoEnvironmentProjectID(r),
				),
			)
			return
		}
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}

	if redirectArgoEnvironment(w, r, created.ID) {
		return
	}
	if retargetFormDialog(w, r, environmentsContentTarget) {
		h.renderEnvironmentList(w, r, environmentListQuery(r), true)
		return
	}

	if r.Header.Get("HX-Request") == "true" {
		w.Header().Set("HX-Redirect", "/environments")
		return
	}
	http.Redirect(w, r, "/environments", http.StatusSeeOther)
}

func (h *EnvironmentHandler) EditEnvironment(
	w http.ResponseWriter,
	r *http.Request,
) {
	idStr := chi.URLParam(r, "id")
	id, err := strconv.ParseInt(idStr, 10, 64)
	if err != nil {
		http.Error(w, invalidEnvironmentIDMessage, http.StatusBadRequest)
		return
	}

	env, err := h.Repo.GetEnvironment(r.Context(), id)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			http.NotFound(w, r)
			return
		}
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}

	if isFragmentRequest(r) {
		if err := pages.EnvironmentFormFragment(&env, false, "").
			Render(r.Context(), w); err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
		}
	} else {
		if err := pages.EnvironmentForm(&env, false, "", r.URL.Path).
			Render(r.Context(), w); err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
		}
	}
}

func environmentVerificationMode(
	r *http.Request,
) (timeoutOnly, missingType bool) {
	if auth.RoleFromContext(r.Context()) != "admin" ||
		r.Form.Has("verification_type") {
		return false, false
	}
	if r.Form.Has("verification_target") {
		return false, true
	}
	return r.Form.Has("verification_timeout_seconds"), false
}

func (h *EnvironmentHandler) UpdateEnvironment(
	w http.ResponseWriter,
	r *http.Request,
) {
	idStr := chi.URLParam(r, "id")
	id, err := strconv.ParseInt(idStr, 10, 64)
	if err != nil {
		http.Error(w, invalidEnvironmentIDMessage, http.StatusBadRequest)
		return
	}

	if err := r.ParseForm(); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}

	name := strings.TrimSpace(r.FormValue("name"))
	if name == "" {
		env := &db.Environment{ID: id, Name: name}
		WriteFormError(
			w,
			r,
			pages.EnvironmentFormFragment(
				env,
				false,
				environmentNameRequiredMessage,
			),
			pages.EnvironmentForm(
				env,
				false,
				environmentNameRequiredMessage,
				r.URL.Path,
			),
		)
		return
	}

	if !environmentVerificationAllowed(w, r) {
		return
	}
	timeoutOnly, missingType := environmentVerificationMode(r)
	if missingType {
		environmentVerificationError(w, r, id, false)
		return
	}
	check, err := environmentVerificationForm(r)
	if err != nil {
		environmentVerificationError(w, r, id, false)
		return
	}
	params := db.UpdateEnvironmentParams{
		ID:                         id,
		Name:                       name,
		VerificationType:           string(check.Kind),
		VerificationTarget:         check.Target,
		VerificationTimeoutSeconds: check.TimeoutSeconds,
		Description: sql.NullString{
			String: r.FormValue("description"),
			Valid:  r.FormValue("description") != "",
		},
		Tags: sql.NullString{
			String: r.FormValue("tags"),
			Valid:  r.FormValue("tags") != "",
		},
	}
	if auth.RoleFromContext(r.Context()) == "admin" &&
		r.Form.Has("verification_type") {
		params.ConfigureVerification = 1
	}

	var env db.Environment
	if timeoutOnly {
		env, err = h.Repo.UpdateEnvironmentTimeoutOnly(r.Context(), params)
	} else {
		env, err = h.Repo.UpdateEnvironment(r.Context(), params)
	}
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			http.NotFound(w, r)
			return
		}
		if IsUniqueViolation(err) {
			env := &db.Environment{
				ID: id, Name: name, Description: params.Description,
				Tags: params.Tags, VerificationType: params.VerificationType,
				VerificationTarget:         params.VerificationTarget,
				VerificationTimeoutSeconds: params.VerificationTimeoutSeconds,
			}
			WriteFormError(
				w,
				r,
				pages.EnvironmentFormFragment(
					env,
					false,
					environmentNameTakenMessage,
				),
				pages.EnvironmentForm(
					env,
					false,
					environmentNameTakenMessage,
					r.URL.Path,
				),
			)
			return
		}
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}

	if retargetFormDialog(w, r, environmentsContentTarget) {
		h.renderEnvironmentList(w, r, environmentListQuery(r), true)
		return
	}
	if r.Header.Get("HX-Request") == "true" {
		if err := pages.EnvironmentFormFragment(&env, false, "").
			Render(r.Context(), w); err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
		}
	} else {
		http.Redirect(w, r, "/environments", http.StatusSeeOther)
	}
}

func (h *EnvironmentHandler) DeleteEnvironment(
	w http.ResponseWriter,
	r *http.Request,
) {
	idStr := chi.URLParam(r, "id")
	id, err := strconv.ParseInt(idStr, 10, 64)
	if err != nil {
		http.Error(w, invalidEnvironmentIDMessage, http.StatusBadRequest)
		return
	}

	if err := h.Repo.DeleteEnvironment(r.Context(), id); err != nil {
		if errors.Is(err, repository.ErrArgoHistory) {
			const msg = "environment cannot be deleted while ArgoCD sync history exists"
			SetToastError(w, msg)
			http.Error(w, msg, http.StatusConflict)
			return
		}
		if errors.Is(err, repository.ErrEnvironmentHasActiveDeployment) ||
			errors.Is(err, repository.ErrEnvironmentReferenced) {
			SetToastError(w, err.Error())
			http.Error(w, err.Error(), http.StatusConflict)
			return
		}
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}

	query := ""
	if retargetFormDialog(w, r, environmentsContentTarget) {
		w.Header().Set("HX-Replace-Url", "false")
		query = environmentListQuery(r)
	}
	h.renderEnvironmentList(w, r, query, true)
}
