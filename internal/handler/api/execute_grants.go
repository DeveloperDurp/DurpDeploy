package api

import (
	"context"
	"database/sql"
	"net/http"
	"slices"

	"durpdeploy/internal/auth"
	"durpdeploy/internal/db"
	"durpdeploy/internal/repository"
	"durpdeploy/internal/roles"
)

type safeEnvironmentSummary struct {
	ID   int64  `json:"id"`
	Name string `json:"name"`
}

type executeGrantProjectSummary struct {
	ID                   int64                    `json:"id"`
	Name                 string                   `json:"name"`
	CanDeploy            bool                     `json:"can_deploy"`
	CanRunRunbooks       bool                     `json:"can_run_runbooks"`
	EligibleEnvironments []safeEnvironmentSummary `json:"eligible_environments"`
}

type executeRunbookGrantDetail struct {
	ProjectID       int64  `json:"project_id"`
	ProjectName     string `json:"project_name"`
	EnvironmentID   int64  `json:"environment_id"`
	EnvironmentName string `json:"environment_name"`
	RunbookID       int64  `json:"runbook_id"`
	RunbookName     string `json:"runbook_name"`
	VersionID       int64  `json:"version_id"`
	Version         int64  `json:"version"`
}

type executeGrantsResponse struct {
	TokenID       string                       `json:"token_id"`
	Scope         string                       `json:"scope"`
	Coverage      string                       `json:"coverage"`
	ExpiresAt     *int64                       `json:"expires_at,omitempty"`
	AllowProjects bool                         `json:"allow_projects"`
	AllowRunbooks bool                         `json:"allow_runbooks"`
	Projects      []executeGrantProjectSummary `json:"projects"`
	RunbookGrants []executeRunbookGrantDetail  `json:"runbook_grants"`
}

type safeReleaseSummary struct {
	ID        int64  `json:"id"`
	ProjectID int64  `json:"project_id"`
	Version   string `json:"version"`
	CreatedAt int64  `json:"created_at"`
}

type safeRunbookVersionSummary struct {
	ID        int64 `json:"id"`
	Version   int64 `json:"version"`
	CreatedAt int64 `json:"created_at"`
}

type safeRunbookSummary struct {
	ID          int64                       `json:"id"`
	ProjectID   int64                       `json:"project_id"`
	Name        string                      `json:"name"`
	Description string                      `json:"description"`
	CreatedAt   int64                       `json:"created_at"`
	Versions    []safeRunbookVersionSummary `json:"versions"`
}

type executeRunbookExecutionSummary struct {
	ID              int64  `json:"id"`
	ProjectID       int64  `json:"project_id"`
	RunbookID       int64  `json:"runbook_id"`
	RunbookName     string `json:"runbook_name,omitempty"`
	VersionID       int64  `json:"runbook_version_id"`
	Version         int64  `json:"version,omitempty"`
	EnvironmentID   int64  `json:"environment_id"`
	EnvironmentName string `json:"environment_name,omitempty"`
	Status          string `json:"status"`
	QueuePosition   int64  `json:"queue_position,omitempty"`
	CreatedAt       int64  `json:"created_at"`
	StartedAt       *int64 `json:"started_at,omitempty"`
	FinishedAt      *int64 `json:"finished_at,omitempty"`
}

type executeDeploymentSummary struct {
	ID              int64  `json:"id"`
	ProjectID       int64  `json:"project_id"`
	ProjectName     string `json:"project_name,omitempty"`
	ReleaseID       int64  `json:"release_id"`
	ReleaseVersion  string `json:"release_version,omitempty"`
	EnvironmentID   int64  `json:"environment_id"`
	EnvironmentName string `json:"environment_name,omitempty"`
	Status          string `json:"status"`
	QueuePosition   int64  `json:"queue_position,omitempty"`
	CreatedAt       int64  `json:"created_at"`
	StartedAt       *int64 `json:"started_at,omitempty"`
	FinishedAt      *int64 `json:"finished_at,omitempty"`
}

type executeRunbookLogEntry struct {
	ID        int64          `json:"id"`
	StepName  sql.NullString `json:"step_name"`
	Line      string         `json:"line"`
	CreatedAt int64          `json:"created_at"`
	StepIndex sql.NullInt64  `json:"step_index"`
	StepState sql.NullString `json:"step_state"`
	Truncated bool           `json:"truncated,omitempty"`
}

type executeRunbookLogPage struct {
	Items         []executeRunbookLogEntry `json:"items"`
	NextBefore    int64                    `json:"next_before"`
	LastID        int64                    `json:"last_id"`
	Limit         int64                    `json:"limit"`
	Before        int64                    `json:"before"`
	ByteLimit     int                      `json:"byte_limit"`
	LineByteLimit int                      `json:"line_byte_limit"`
}

// swagger:route GET /execute-grants tokens listExecuteGrants
//
// List safe execution grants authorized for the current execute-only API token.
// Returns non-secret project, environment, and pinned runbook metadata without
// exposing scripts, step definitions, or variables.
//
//	Produces:
//	- application/json
//
//	Security:
//	  bearer:
//
//	Responses:
//	  200: body:ExecuteGrantsResponse
//	  401: body:UnauthorizedError
//	  403: body:ForbiddenError
//	  500: body:ServerError
func (h *APITokenHandler) ListExecuteGrants(
	w http.ResponseWriter, r *http.Request,
) {
	ctx := r.Context()
	if !auth.IsExecuteToken(ctx) {
		RespondError(
			w,
			http.StatusForbidden,
			"endpoint is available only for execute-scoped API tokens",
		)
		return
	}
	user := auth.UserFromContext(ctx)
	token := auth.TokenFromContext(ctx)
	if user == nil || token == nil || token.Execute == nil {
		RespondError(w, http.StatusUnauthorized, "unauthenticated")
		return
	}
	resp := executeGrantsResponse{
		TokenID:       token.ID,
		Scope:         token.Scope,
		Coverage:      token.Execute.Coverage,
		ExpiresAt:     token.ExpiresAt,
		AllowProjects: token.Execute.AllowProjects,
		AllowRunbooks: token.Execute.AllowRunbooks,
		Projects:      []executeGrantProjectSummary{},
		RunbookGrants: []executeRunbookGrantDetail{},
	}
	if token.Execute.Coverage == repository.ExecuteCoveragePinned {
		grants, err := h.activePinnedGrants(ctx, *user, token.ID)
		if err != nil {
			RespondError(
				w, http.StatusInternalServerError, "could not load grants",
			)
			return
		}
		resp.RunbookGrants = grants
		RespondJSON(w, http.StatusOK, resp)
		return
	}
	projects, err := h.activeExecuteProjects(ctx, *user, token)
	if err != nil {
		RespondError(
			w, http.StatusInternalServerError, "could not load grants",
		)
		return
	}
	resp.Projects = projects
	RespondJSON(w, http.StatusOK, resp)
}

func (h *APITokenHandler) activePinnedGrants(
	ctx context.Context, user db.User, tokenID string,
) ([]executeRunbookGrantDetail, error) {
	rows, err := h.repo.Queries.ListApiTokenRunbookGrantDetails(ctx, tokenID)
	if err != nil {
		return nil, err
	}
	out := make([]executeRunbookGrantDetail, 0, len(rows))
	for _, row := range rows {
		effective, member, err := repository.EffectiveProjectRole(
			ctx, h.repo.Queries, user, row.ProjectID,
		)
		if err != nil || !member || !roles.AtLeast(effective, "maintainer") {
			continue
		}
		version, err := h.repo.Queries.GetRunbookVersion(
			ctx,
			db.GetRunbookVersionParams{
				ID:        row.VersionID,
				RunbookID: row.RunbookID,
			},
		)
		if err != nil {
			continue
		}
		release, err := h.repo.Queries.GetRelease(ctx, version.ReleaseID)
		if err != nil {
			continue
		}
		digest, err := repository.ComputeRunbookVersionDigest(
			ctx, h.repo.Queries, version, release,
		)
		if err != nil || digest != row.VersionDigest {
			continue
		}
		out = append(out, executeRunbookGrantDetail{
			ProjectID:       row.ProjectID,
			ProjectName:     row.ProjectName,
			EnvironmentID:   row.EnvironmentID,
			EnvironmentName: row.EnvironmentName,
			RunbookID:       row.RunbookID,
			RunbookName:     row.RunbookName,
			VersionID:       row.VersionID,
			Version:         row.VersionNumber,
		})
	}
	return out, nil
}

func (h *APITokenHandler) activeExecuteProjects(
	ctx context.Context, user db.User, token *auth.TokenAccess,
) ([]executeGrantProjectSummary, error) {
	var projects []db.Project
	var err error
	if user.Role == "admin" {
		projects, err = h.repo.Queries.ListProjects(ctx)
	} else {
		projects, err = h.repo.Queries.ListProjectsForUser(ctx, user.ID)
	}
	if err != nil {
		return nil, err
	}
	allEnvs, err := h.repo.Queries.ListEnvironments(ctx)
	if err != nil {
		return nil, err
	}
	envByID := make(map[int64]safeEnvironmentSummary, len(allEnvs))
	allSafeEnvs := make([]safeEnvironmentSummary, 0, len(allEnvs))
	for _, e := range allEnvs {
		summary := safeEnvironmentSummary{ID: e.ID, Name: e.Name}
		envByID[e.ID] = summary
		allSafeEnvs = append(allSafeEnvs, summary)
	}
	out := make([]executeGrantProjectSummary, 0, len(projects))
	for _, project := range projects {
		if token.Execute.Coverage == repository.ExecuteCoverageScoped &&
			!slices.Contains(token.ProjectIDs, project.ID) {
			continue
		}
		effective, member, err := repository.EffectiveProjectRole(
			ctx, h.repo.Queries, user, project.ID,
		)
		if err != nil || !member {
			continue
		}
		canDeploy := token.Execute.AllowProjects &&
			roles.AtLeast(effective, "deployer")
		canRunRunbooks := token.Execute.AllowRunbooks &&
			roles.AtLeast(effective, "maintainer")
		if !canDeploy && !canRunRunbooks {
			continue
		}
		eligible := allSafeEnvs
		if project.LifecycleID.Valid {
			stages, err := h.repo.Queries.ListLifecycleStages(
				ctx, project.LifecycleID.Int64,
			)
			if err != nil {
				return nil, err
			}
			eligible = make([]safeEnvironmentSummary, 0, len(stages))
			for _, stage := range stages {
				if env, ok := envByID[stage.EnvironmentID]; ok {
					eligible = append(eligible, env)
				}
			}
		}
		out = append(out, executeGrantProjectSummary{
			ID:                   project.ID,
			Name:                 project.Name,
			CanDeploy:            canDeploy,
			CanRunRunbooks:       canRunRunbooks,
			EligibleEnvironments: eligible,
		})
	}
	return out, nil
}

// swagger:route GET /execute-grants/projects/{id}/releases tokens listExecuteProjectReleases
//
// List safe release metadata for an authorized project execute token.
// Excludes step definitions, scripts, and variables.
//
//	Produces:
//	- application/json
//
//	Security:
//	  bearer:
//
//	Responses:
//	  200: body:SafeReleaseListResponse
//	  400: body:BadRequestError
//	  401: body:UnauthorizedError
//	  403: body:ForbiddenError
//	  404: body:NotFoundError
//	  500: body:ServerError
func (h *APITokenHandler) ListExecuteProjectReleases(
	w http.ResponseWriter, r *http.Request,
) {
	ctx := r.Context()
	if !auth.IsExecuteToken(ctx) {
		RespondError(
			w,
			http.StatusForbidden,
			"endpoint is available only for execute-scoped API tokens",
		)
		return
	}
	token := auth.TokenFromContext(ctx)
	if token == nil || token.Execute == nil || !token.Execute.AllowProjects {
		RespondError(
			w,
			http.StatusForbidden,
			"token is not authorized for project deployment execution",
		)
		return
	}
	projectID, limit, offset, ok := projectPageParams(w, r, h.repo)
	if !ok {
		return
	}
	rows, err := h.repo.Queries.ListSafeReleasesByProjectPaginated(
		ctx,
		db.ListSafeReleasesByProjectPaginatedParams{
			ProjectID: projectID, Limit: limit, Offset: offset,
		},
	)
	if err != nil {
		RespondError(
			w, http.StatusInternalServerError, "could not list releases",
		)
		return
	}
	total, err := h.repo.Queries.CountReleasesByProject(ctx, projectID)
	if err != nil {
		RespondError(
			w, http.StatusInternalServerError, "could not count releases",
		)
		return
	}
	items := make([]any, 0, len(rows))
	for _, row := range rows {
		items = append(items, safeReleaseSummary{
			ID:        row.ID,
			ProjectID: row.ProjectID,
			Version:   row.Version,
			CreatedAt: row.CreatedAt,
		})
	}
	RespondJSON(w, http.StatusOK, PaginatedResponse{
		Items: items, Total: total, Limit: limit, Offset: offset,
	})
}

// swagger:route GET /execute-grants/projects/{id}/runbooks tokens listExecuteProjectRunbooks
//
// List safe runbook and version metadata for an authorized runbook execute token.
// Excludes step definitions, scripts, and variables.
//
//	Produces:
//	- application/json
//
//	Security:
//	  bearer:
//
//	Responses:
//	  200: body:SafeRunbookListResponse
//	  400: body:BadRequestError
//	  401: body:UnauthorizedError
//	  403: body:ForbiddenError
//	  404: body:NotFoundError
//	  500: body:ServerError
func (h *APITokenHandler) ListExecuteProjectRunbooks(
	w http.ResponseWriter, r *http.Request,
) {
	ctx := r.Context()
	if !auth.IsExecuteToken(ctx) {
		RespondError(
			w,
			http.StatusForbidden,
			"endpoint is available only for execute-scoped API tokens",
		)
		return
	}
	token := auth.TokenFromContext(ctx)
	user := auth.UserFromContext(ctx)
	if token == nil || token.Execute == nil || !token.Execute.AllowRunbooks ||
		user == nil {
		RespondError(
			w,
			http.StatusForbidden,
			"token is not authorized for runbook execution",
		)
		return
	}
	projectID, limit, offset, ok := projectPageParams(w, r, h.repo)
	if !ok {
		return
	}
	if token.Execute.Coverage == repository.ExecuteCoveragePinned {
		h.listPinnedProjectRunbooks(
			w,
			r,
			*user,
			token.ID,
			projectID,
			limit,
			offset,
		)
		return
	}
	rows, err := h.repo.Queries.ListSafeRunbooksByProjectPaginated(
		ctx,
		db.ListSafeRunbooksByProjectPaginatedParams{
			ProjectID: projectID, Limit: limit, Offset: offset,
		},
	)
	if err != nil {
		RespondError(
			w, http.StatusInternalServerError, "could not list runbooks",
		)
		return
	}
	total, err := h.repo.Queries.CountRunbooksByProject(ctx, projectID)
	if err != nil {
		RespondError(
			w, http.StatusInternalServerError, "could not count runbooks",
		)
		return
	}
	versionRows, err := h.repo.Queries.ListSafeRunbookVersionsByProject(
		ctx, projectID,
	)
	if err != nil {
		RespondError(
			w,
			http.StatusInternalServerError,
			"could not list runbook versions",
		)
		return
	}
	versionsByRunbook := make(map[int64][]safeRunbookVersionSummary)
	for _, v := range versionRows {
		versionsByRunbook[v.RunbookID] = append(
			versionsByRunbook[v.RunbookID],
			safeRunbookVersionSummary{
				ID: v.ID, Version: v.Version, CreatedAt: v.CreatedAt,
			},
		)
	}
	items := make([]any, 0, len(rows))
	for _, row := range rows {
		versions := versionsByRunbook[row.ID]
		if versions == nil {
			versions = []safeRunbookVersionSummary{}
		}
		items = append(items, safeRunbookSummary{
			ID:          row.ID,
			ProjectID:   row.ProjectID,
			Name:        row.Name,
			Description: row.Description,
			CreatedAt:   row.CreatedAt,
			Versions:    versions,
		})
	}
	RespondJSON(w, http.StatusOK, PaginatedResponse{
		Items: items, Total: total, Limit: limit, Offset: offset,
	})
}

func (h *APITokenHandler) listPinnedProjectRunbooks(
	w http.ResponseWriter,
	r *http.Request,
	user db.User,
	tokenID string,
	projectID, limit, offset int64,
) {
	grants, err := h.activePinnedGrants(r.Context(), user, tokenID)
	if err != nil {
		RespondError(
			w, http.StatusInternalServerError, "could not list runbooks",
		)
		return
	}
	byRunbook := make(map[int64]*safeRunbookSummary)
	order := make([]int64, 0)
	seenVersion := make(map[[2]int64]struct{})
	for _, g := range grants {
		if g.ProjectID != projectID {
			continue
		}
		summary, ok := byRunbook[g.RunbookID]
		if !ok {
			rb, err := h.repo.Queries.GetRunbook(
				r.Context(),
				db.GetRunbookParams{ID: g.RunbookID, ProjectID: projectID},
			)
			if err != nil {
				continue
			}
			summary = &safeRunbookSummary{
				ID:          rb.ID,
				ProjectID:   rb.ProjectID,
				Name:        rb.Name,
				Description: rb.Description,
				CreatedAt:   rb.CreatedAt,
				Versions:    []safeRunbookVersionSummary{},
			}
			byRunbook[g.RunbookID] = summary
			order = append(order, g.RunbookID)
		}
		key := [2]int64{g.RunbookID, g.VersionID}
		if _, dup := seenVersion[key]; dup {
			continue
		}
		seenVersion[key] = struct{}{}
		vRow, err := h.repo.Queries.GetRunbookVersion(
			r.Context(),
			db.GetRunbookVersionParams{ID: g.VersionID, RunbookID: g.RunbookID},
		)
		if err != nil {
			continue
		}
		summary.Versions = append(summary.Versions, safeRunbookVersionSummary{
			ID:        vRow.ID,
			Version:   vRow.Version,
			CreatedAt: vRow.CreatedAt,
		})
	}
	all := make([]safeRunbookSummary, 0, len(order))
	for _, id := range order {
		all = append(all, *byRunbook[id])
	}
	paged := tokenPage(all, limit, offset)
	items := make([]any, 0, len(paged))
	for _, item := range paged {
		items = append(items, item)
	}
	RespondJSON(w, http.StatusOK, PaginatedResponse{
		Items: items, Total: int64(len(all)), Limit: limit, Offset: offset,
	})
}
