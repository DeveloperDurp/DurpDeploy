package api

import (
	"net/http"
	"slices"

	"durpdeploy/internal/audit"
	"durpdeploy/internal/auth"
	"durpdeploy/internal/db"
	"durpdeploy/internal/handler"
	"durpdeploy/internal/window"
)

// Windows replaces a complete weekly policy in one transaction. The project
// route requires author access for writes. Shared writes require admin access.
func (h *EnvironmentHandler) Windows(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	var projectID int64
	param := "id"
	if _, scoped := auth.ProjectIDFromContext(ctx); scoped {
		var ok bool
		projectID, ok = requireExistingProject(w, r, h.repo)
		if !ok {
			return
		}
		param = "envId"
	}
	envID, ok := parseIDParam(w, r, param)
	if !ok || !h.windowEnvironmentVisible(w, r, envID) {
		return
	}

	var policy window.Policy
	switch r.Method {
	case http.MethodGet:
		var err error
		policy, err = h.repo.DeploymentWindows(ctx, envID, projectID)
		if err != nil {
			handler.WindowError(w, r, err)
			return
		}
	case http.MethodPut:
		if !readJSONBool(w, r, &policy) {
			return
		}
		if err := policy.Validate(projectID != 0); err != nil {
			RespondError(w, http.StatusUnprocessableEntity, err.Error())
			return
		}
	case http.MethodDelete:
		policy.Mode = window.Unrestricted
		if projectID != 0 {
			policy.Mode = window.Inherit
		}
	default:
		MethodNotAllowedJSON(w, r)
		return
	}

	if policy.Windows == nil {
		policy.Windows = []window.Window{}
	}
	if r.Method != http.MethodGet {
		err := h.repo.SetDeploymentWindows(ctx, envID, projectID, policy)
		if err != nil {
			handler.WindowError(w, r, err)
			return
		}
		audit.SetWindowChanged(r)
		if r.Method == http.MethodDelete {
			w.WriteHeader(http.StatusNoContent)
			return
		}
	}
	RespondJSON(w, http.StatusOK, policy)
}

func (h *EnvironmentHandler) windowEnvironmentVisible(
	w http.ResponseWriter, r *http.Request, id int64,
) bool {
	if auth.ScopedTokenID(r.Context()) != "" {
		envs, err := h.tokenEnvironments(r)
		if err != nil {
			handler.WindowError(w, r, err)
			return false
		}
		if !slices.ContainsFunc(envs, func(e db.Environment) bool {
			return e.ID == id
		}) {
			RespondError(w, http.StatusNotFound, "Environment not found")
			return false
		}
	} else if _, err := h.repo.Queries.GetEnvironment(r.Context(), id); err != nil {
		handler.WindowError(w, r, err)
		return false
	}
	return true
}
