package handler

import (
	"database/sql"
	"errors"
	"fmt"
	"net/http"
	"strconv"

	"github.com/go-chi/chi/v5"

	"durpdeploy/internal/audit"
	"durpdeploy/internal/auth"
	"durpdeploy/internal/db"
	"durpdeploy/internal/window"
	"durpdeploy/views/pages"
)

func WindowError(w http.ResponseWriter, r *http.Request, err error) {
	if errors.Is(err, sql.ErrNoRows) {
		auth.RenderRequestError(w, r, http.StatusNotFound,
			"Environment or project not found")
		return
	}
	auth.RenderRequestError(w, r, http.StatusInternalServerError,
		"Cannot access deployment windows")
}

func (h *EnvironmentHandler) ProjectWindows(
	w http.ResponseWriter, r *http.Request,
) {
	ctx := r.Context()
	id, _ := auth.ProjectIDFromContext(ctx)
	project, err := h.Repo.Queries.GetProject(ctx, id)
	if err != nil {
		WindowError(w, r, err)
		return
	}
	envs, err := h.Repo.Queries.ListEnvironments(ctx)
	if err != nil {
		WindowError(w, r, err)
		return
	}
	overrides, err := h.Repo.DeploymentWindowOverrides(ctx, id)
	if err != nil {
		WindowError(w, r, err)
		return
	}
	if err := pages.ProjectWindows(project, envs, overrides, r.URL.Path).
		Render(ctx, w); err != nil {
		WindowError(w, r, err)
	}
}

func (h *EnvironmentHandler) Windows(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	var project db.Project
	param := "id"
	if id, scoped := auth.ProjectIDFromContext(ctx); scoped {
		var err error
		project, err = h.Repo.Queries.GetProject(ctx, id)
		if err != nil {
			WindowError(w, r, err)
			return
		}
		param = "envId"
	}
	id, err := strconv.ParseInt(chi.URLParam(r, param), 10, 64)
	if err != nil || id < 1 {
		http.Error(w, invalidEnvironmentIDMessage, http.StatusBadRequest)
		return
	}
	env, err := h.Repo.Queries.GetEnvironment(ctx, id)
	if err != nil {
		WindowError(w, r, err)
		return
	}
	defaults, err := h.Repo.DeploymentWindows(ctx, id, 0)
	if err != nil {
		WindowError(w, r, err)
		return
	}
	path := fmt.Sprintf("/environments/%d/deployment-windows", env.ID)
	if project.ID != 0 {
		path = fmt.Sprintf("/projects/%d%s", project.ID, path)
	}
	policy := defaults
	message := ""
	if r.Method == http.MethodPost {
		if err := r.ParseForm(); err != nil {
			http.Error(w, "Invalid form", http.StatusBadRequest)
			return
		}
		policy = windowForm(r)
		switch validation := policy.Validate(project.ID != 0); {
		case len(policy.Windows) > window.MaxWindows:
			http.Error(w, validation.Error(), http.StatusUnprocessableEntity)
			return
		case r.PostForm.Has("add"), r.PostForm.Has("remove"):
			// Render the edited rows without changing the stored policy.
		case validation != nil:
			message = validation.Error()
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			w.WriteHeader(http.StatusUnprocessableEntity)
		default:
			err := h.Repo.SetDeploymentWindows(ctx, id, project.ID, policy)
			if err != nil {
				WindowError(w, r, err)
				return
			}
			audit.SetWindowChanged(r)
			http.Redirect(w, r, path+"?saved=1", http.StatusSeeOther)
			return
		}
	} else if project.ID != 0 {
		policy, err = h.Repo.DeploymentWindows(ctx, id, project.ID)
		if err != nil {
			WindowError(w, r, err)
			return
		}
	}
	if err := pages.DeploymentWindows(project, env, defaults, policy,
		path, message, r.Method == http.MethodGet && r.URL.Query().Has("saved")).
		Render(ctx, w); err != nil {
		WindowError(w, r, err)
	}
}

func windowForm(r *http.Request) window.Policy {
	form := r.PostForm
	policy := window.Policy{Mode: form.Get("mode")}
	if policy.Mode != window.Custom {
		return policy
	}
	for i := 0; form.Has("start_" + strconv.Itoa(i)); i++ {
		index := strconv.Itoa(i)
		if index == form.Get("remove") {
			continue
		}
		item := window.Window{
			Start: form.Get("start_" + index), End: form.Get("end_" + index),
		}
		for _, value := range form["days_"+index] {
			day, err := strconv.Atoi(value)
			if err != nil {
				day = -1
			}
			item.Days = append(item.Days, day)
		}
		policy.Windows = append(policy.Windows, item)
	}
	if form.Has("add") {
		policy.Windows = append(policy.Windows, window.Window{})
	}
	return policy
}
