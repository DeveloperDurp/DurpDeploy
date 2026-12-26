package api

import (
	"database/sql"
	"errors"
	"net/http"

	"durpdeploy/internal/audit"
	"durpdeploy/internal/auth"
	"durpdeploy/internal/db"
	"durpdeploy/internal/handler"
	"durpdeploy/internal/logscrub"
	"durpdeploy/internal/notify"
	"durpdeploy/internal/provenance"
	"durpdeploy/internal/repository"
)

const invalidProjectIDMessage = "Invalid project ID"

type ProjectHandler struct {
	repo *repository.Repository
}

func NewProjectHandler(repo *repository.Repository) *ProjectHandler {
	return &ProjectHandler{repo: repo}
}

type projectRequest struct {
	Name                 string  `json:"name"`
	Description          string  `json:"description"`
	LifecycleID          int64   `json:"lifecycle_id"`
	DefaultRepositoryURL *string `json:"default_repository_url"`
	AutoDeployDisabled   *bool   `json:"auto_deploy_disabled"`
	AutoPromote          *bool   `json:"auto_promote"`
}

type createProjectRequest struct {
	projectRequest
	GroupID *int64 `json:"group_id"`
}

type projectNotificationsRequest struct {
	ClearSlackWebhookURL   bool   `json:"clear_slack_webhook_url"`
	ClearGotifyToken       bool   `json:"clear_gotify_token"`
	ClearDiscordWebhookURL bool   `json:"clear_discord_webhook_url"`
	SlackWebhookURL        string `json:"slack_webhook_url"`
	NotifyEmails           string `json:"notify_emails"`
	GotifyURL              string `json:"gotify_url"`
	GotifyToken            string `json:"gotify_token"`
	DiscordWebhookURL      string `json:"discord_webhook_url"`
}

type projectResponse struct {
	ReleaseAvailability         *repository.ProjectReleaseAvailability `json:"release_availability,omitempty"`
	AutoDeploy                  *repository.ProjectAutoDeployStatus    `json:"auto_deploy,omitempty"`
	AutoDeployDisabled          bool                                   `json:"auto_deploy_disabled"`
	AutoPromote                 bool                                   `json:"auto_promote"`
	SlackWebhookURLConfigured   bool                                   `json:"slack_webhook_url_configured"`
	GotifyTokenConfigured       bool                                   `json:"gotify_token_configured"`
	DiscordWebhookURLConfigured bool                                   `json:"discord_webhook_url_configured"`
	ID                          int64                                  `json:"id"`
	Name                        string                                 `json:"name"`
	Description                 string                                 `json:"description"`
	DefaultRepositoryURL        string                                 `json:"default_repository_url"`
	CreatedAt                   int64                                  `json:"created_at"`
	LifecycleID                 *int64                                 `json:"lifecycle_id"`
	GroupID                     *int64                                 `json:"group_id"`
	SlackWebhookURL             string                                 `json:"slack_webhook_url"`
	NotifyEmails                string                                 `json:"notify_emails"`
	GotifyURL                   string                                 `json:"gotify_url"`
	GotifyToken                 string                                 `json:"gotify_token"`
	DiscordWebhookURL           string                                 `json:"discord_webhook_url"`
}

func toProjectResponse(
	p db.Project,
	scrubber *logscrub.Scrubber,
) projectResponse {
	var lcID *int64
	var groupID *int64
	if p.GroupID.Valid {
		groupID = &p.GroupID.Int64
	}
	if p.LifecycleID.Valid {
		lcID = &p.LifecycleID.Int64
	}
	return projectResponse{
		ID:          p.ID,
		Name:        p.Name,
		Description: p.Description.String,
		DefaultRepositoryURL: provenance.PublicRepositoryURL(
			p.DefaultRepositoryUrl, scrubber,
		),
		CreatedAt:                   p.CreatedAt,
		LifecycleID:                 lcID,
		GroupID:                     groupID,
		AutoDeployDisabled:          p.AutoDeployDisabled != 0,
		AutoPromote:                 p.AutoPromote != 0,
		SlackWebhookURL:             "",
		SlackWebhookURLConfigured:   p.SlackWebhookUrl.String != "",
		NotifyEmails:                p.NotifyEmails.String,
		GotifyURL:                   p.GotifyUrl.String,
		GotifyToken:                 "",
		GotifyTokenConfigured:       p.GotifyToken.String != "",
		DiscordWebhookURL:           "",
		DiscordWebhookURLConfigured: p.DiscordWebhookUrl.String != "",
	}
}

type projectNotificationResponse struct {
	SlackWebhookURLConfigured   bool   `json:"slack_webhook_url_configured"`
	GotifyTokenConfigured       bool   `json:"gotify_token_configured"`
	DiscordWebhookURLConfigured bool   `json:"discord_webhook_url_configured"`
	ID                          int64  `json:"id"`
	Name                        string `json:"name"`
	Description                 string `json:"description"`
	SlackWebhookURL             string `json:"slack_webhook_url"`
	NotifyEmails                string `json:"notify_emails"`
	GotifyURL                   string `json:"gotify_url"`
	GotifyToken                 string `json:"gotify_token"`
	DiscordWebhookURL           string `json:"discord_webhook_url"`
	CreatedAt                   int64  `json:"created_at"`
}

func toProjectNotificationResponse(p db.Project) projectNotificationResponse {
	return projectNotificationResponse{
		ID:                          p.ID,
		Name:                        p.Name,
		Description:                 p.Description.String,
		SlackWebhookURL:             "",
		SlackWebhookURLConfigured:   p.SlackWebhookUrl.String != "",
		NotifyEmails:                p.NotifyEmails.String,
		GotifyURL:                   p.GotifyUrl.String,
		GotifyToken:                 "",
		GotifyTokenConfigured:       p.GotifyToken.String != "",
		DiscordWebhookURL:           "",
		DiscordWebhookURLConfigured: p.DiscordWebhookUrl.String != "",
		CreatedAt:                   p.CreatedAt,
	}
}

// swagger:route GET /projects projects listProjects
//
// List projects the authenticated user can access.
//
//	Produces:
//	- application/json
//
//
//	Security:
//	  bearer:
//
//	Responses:
//	  200: body:ProjectListResponse
//	  401: body:UnauthorizedError
//	  500: body:ServerError
func (h *ProjectHandler) ListProjects(w http.ResponseWriter, r *http.Request) {
	user := auth.UserFromContext(r.Context())
	if user == nil {
		RespondJSON(
			w,
			http.StatusUnauthorized,
			map[string]string{"error": "unauthorized"},
		)
		return
	}
	options, err := handler.ParseProjectCatalogOptions(r.URL.Query())
	if err != nil {
		RespondError(w, 400, err.Error())
		return
	}
	rows, total, err := h.repo.ProjectCatalog(
		r.Context(),
		handler.ProjectCatalogAccess(r),
		options,
	)
	if err != nil {
		RespondError(w, 500, "could not list projects")
		return
	}
	items := make([]any, len(rows))
	availability, err := h.repo.ReleaseAvailability(r.Context(), rows)
	if err != nil {
		RespondError(w, 500, "could not load release availability")
		return
	}
	scrubber := h.repo.NewScrubber(nil)
	for i, project := range rows {
		item := toProjectResponse(project, scrubber)
		state := availability[project.ID]
		item.ReleaseAvailability = &state
		items[i] = item
	}

	RespondJSON(w, http.StatusOK, PaginatedResponse{
		Items:  items,
		Total:  total,
		Limit:  options.Limit,
		Offset: options.Offset,
	})
}

// swagger:route POST /projects projects createProject
//
// Create a new project. Lifecycle assignment requires a global admin.
// An optional group_id selects a visible group. Omit it or send null for Ungrouped.
//
//	Consumes:
//	- application/json
//
//	Produces:
//	- application/json
//
//
//	Security:
//	  bearer:
//
//	Responses:
//	  413: body:RequestEntityTooLargeError
//	  201: body:ProjectResponse
//	  400: body:BadRequestError
//	  401: body:UnauthorizedError
//	  403: body:ForbiddenError
//	  404: body:NotFoundError
//	  409: body:ConflictError
//	  422: body:ValidationError
//	  500: body:ServerError
func (h *ProjectHandler) CreateProject(w http.ResponseWriter, r *http.Request) {
	var req createProjectRequest
	if !readJSONBool(w, r, &req) {
		return
	}

	name := trimSpace(req.Name)
	if name == "" {
		RespondError(w, http.StatusBadRequest, "Name is required")
		return
	}
	if !h.authorizeLifecycle(w, r, 0, req.LifecycleID) {
		return
	}
	if req.GroupID != nil && *req.GroupID <= 0 {
		RespondError(w, 422, "group_id must be a positive integer or null")
		return
	}
	defaultRepositoryURL, ok := h.validateProjectRepositoryURL(
		w,
		req.DefaultRepositoryURL,
	)
	if !ok {
		return
	}

	params := db.CreateProjectParams{
		Name:                 name,
		DefaultRepositoryUrl: defaultRepositoryURL.String,
		Description: sql.NullString{
			String: req.Description,
			Valid:  req.Description != "",
		},
		AutoDeployDisabled: lifecycleStageApproval(req.AutoDeployDisabled, 0),
		AutoPromote:        lifecycleStageApproval(req.AutoPromote, 0),
	}

	created, err := h.repo.CreateProject(
		r.Context(), params, handler.ProjectCatalogAccess(r), req.GroupID,
	)
	if err != nil {
		if errors.Is(err, repository.ErrProjectName) {
			RespondError(w, http.StatusUnprocessableEntity, err.Error())
			return
		}
		if errors.Is(err, sql.ErrNoRows) {
			RespondError(w, 404, "group not found")
			return
		}
		if handler.IsUniqueViolation(err) {
			RespondError(
				w,
				http.StatusConflict,
				"A project with this name already exists",
			)
			return
		}
		RespondError(w, http.StatusInternalServerError, err.Error())
		return
	}

	if err := handler.ApplyLifecycleSelection(
		r.Context(),
		h.repo,
		created.ID,
		req.LifecycleID,
	); err != nil {
		RespondError(w, http.StatusInternalServerError, err.Error())
		return
	}

	created, err = h.repo.Queries.GetProject(r.Context(), created.ID)
	if err != nil {
		RespondError(w, http.StatusInternalServerError, err.Error())
		return
	}

	audit.SetProjectDeploymentPolicy(r, created)
	item := toProjectResponse(created, h.repo.NewScrubber(nil))
	if status, err := h.repo.ProjectAutoDeployStatus(
		r.Context(), created,
	); err == nil {
		item.AutoDeploy = &status
	}
	RespondJSON(w, http.StatusCreated, item)
}

// swagger:route GET /projects/{id} projects getProject
//
// Get a project by ID.
//
//	Produces:
//	- application/json
//
//
//	Security:
//	  bearer:
//
//	Responses:
//
// 413: body:RequestEntityTooLargeError
//
//	200: body:ProjectResponse
//	400: body:BadRequestError
//	401: body:UnauthorizedError
//	404: body:NotFoundError
//	500: body:ServerError
func (h *ProjectHandler) GetProject(w http.ResponseWriter, r *http.Request) {
	id, err := parseParamInt(r, "id")
	if err != nil {
		RespondError(w, http.StatusBadRequest, invalidProjectIDMessage)
		return
	}

	project, err := h.repo.Queries.GetProject(r.Context(), id)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			RespondError(w, http.StatusNotFound, projectNotFoundMessage)
			return
		}
		RespondError(w, http.StatusInternalServerError, err.Error())
		return
	}

	availability, err := h.repo.ReleaseAvailability(
		r.Context(),
		[]db.Project{project},
	)
	if err != nil {
		RespondError(w, 500, "could not load release availability")
		return
	}
	item := toProjectResponse(project, h.repo.NewScrubber(nil))
	state := availability[project.ID]
	item.ReleaseAvailability = &state
	autoDeploy, err := h.repo.ProjectAutoDeployStatus(r.Context(), project)
	if err != nil {
		RespondError(w, 500, "could not load auto-deploy status")
		return
	}
	item.AutoDeploy = &autoDeploy
	RespondJSON(w, http.StatusOK, item)
}

// swagger:route PUT /projects/{id} projects updateProject
//
// Update a project. Only a global admin can assign a different lifecycle.
//
//	Consumes:
//	- application/json
//
//	Produces:
//	- application/json
//
//
//	Security:
//	  bearer:
//
//	Responses:
//	  413: body:RequestEntityTooLargeError
//	  200: body:ProjectResponse
//	  400: body:BadRequestError
//	  401: body:UnauthorizedError
//	  404: body:NotFoundError
//	  403: body:ForbiddenError
//	  422: body:ValidationError
//	  409: body:ConflictError
//	  500: body:ServerError
func (h *ProjectHandler) UpdateProject(w http.ResponseWriter, r *http.Request) {
	id, err := parseParamInt(r, "id")
	if err != nil {
		RespondError(w, http.StatusBadRequest, invalidProjectIDMessage)
		return
	}

	var req projectRequest
	if !readJSONBool(w, r, &req) {
		return
	}
	if !h.authorizeLifecycle(w, r, id, req.LifecycleID) {
		return
	}

	name := trimSpace(req.Name)
	if name == "" {
		RespondError(w, http.StatusBadRequest, "Name is required")
		return
	}
	defaultRepositoryURL, ok := h.validateProjectRepositoryURL(
		w,
		req.DefaultRepositoryURL,
	)
	if !ok {
		return
	}

	flag := func(value *bool) sql.NullInt64 {
		return sql.NullInt64{
			Int64: lifecycleStageApproval(value, 0),
			Valid: value != nil,
		}
	}

	updated, err := handler.UpdateProjectWithLifecycle(
		r.Context(),
		h.repo,
		db.UpdateProjectParams{
			ID:                   id,
			Name:                 name,
			DefaultRepositoryUrl: defaultRepositoryURL,
			Description: sql.NullString{
				String: req.Description,
				Valid:  req.Description != "",
			},
			AutoDeployDisabled: flag(req.AutoDeployDisabled),
			AutoPromote:        flag(req.AutoPromote),
		},
		req.LifecycleID,
	)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			RespondError(w, http.StatusNotFound, "Project not found")
			return
		}
		if errors.Is(err, repository.ErrProjectName) {
			RespondError(w, http.StatusUnprocessableEntity, err.Error())
			return
		}
		if errors.Is(err, handler.ErrLifecycleAssignmentForbidden) ||
			errors.Is(err, handler.ErrLifecycleRemovalForbidden) {
			RespondError(w, http.StatusForbidden, err.Error())
			return
		}
		if handler.IsUniqueViolation(err) {
			RespondError(
				w,
				http.StatusConflict,
				"A project with this name already exists",
			)
			return
		}
		RespondError(w, http.StatusInternalServerError, err.Error())
		return
	}

	audit.SetProjectDeploymentPolicy(r, updated)
	item := toProjectResponse(updated, h.repo.NewScrubber(nil))
	if status, err := h.repo.ProjectAutoDeployStatus(
		r.Context(), updated,
	); err == nil {
		item.AutoDeploy = &status
	}
	RespondJSON(w, http.StatusOK, item)
}

func (h *ProjectHandler) validateProjectRepositoryURL(
	w http.ResponseWriter, value *string,
) (sql.NullString, bool) {
	if value == nil {
		return sql.NullString{}, true
	}
	source := provenance.Source{RepositoryURL: *value}
	if err := source.ValidateWithScrubber(h.repo.NewScrubber(nil)); err != nil {
		RespondError(w, http.StatusUnprocessableEntity,
			"default_repository_url: "+err.Error())
		return sql.NullString{}, false
	}
	return sql.NullString{String: *value, Valid: true}, true
}

// swagger:route DELETE /projects/{id} projects deleteProject
//
// Delete a project.
//
//	Security:
//	  bearer:
//
//	Responses:
//	  413: body:RequestEntityTooLargeError
//	  204: body:EmptyResponse
//	  400: body:BadRequestError
//	  401: body:UnauthorizedError
//	  409: body:ConflictError
//	  500: body:ServerError
func (h *ProjectHandler) DeleteProject(w http.ResponseWriter, r *http.Request) {
	id, err := parseParamInt(r, "id")
	if err != nil {
		RespondError(w, http.StatusBadRequest, invalidProjectIDMessage)
		return
	}

	if err := h.repo.DeleteProject(r.Context(), id); err != nil {
		if errors.Is(err, repository.ErrProjectHasActiveRunbook) ||
			errors.Is(err, repository.ErrArgoHistory) {
			RespondError(w, http.StatusConflict, err.Error())
			return
		}
		RespondError(w, http.StatusInternalServerError, err.Error())
		return
	}

	w.WriteHeader(http.StatusNoContent)
}

// swagger:route GET /projects/{id}/notifications projects getProjectNotifications
//
// Get project notification settings.
//
//	Produces:
//	- application/json
//
//
//	Security:
//	  bearer:
//
//	Responses:
//
// 413: body:RequestEntityTooLargeError
//
//	200: body:ProjectNotificationResponse
//	400: body:BadRequestError
//	401: body:UnauthorizedError
//	404: body:NotFoundError
//	500: body:ServerError
func (h *ProjectHandler) GetProjectNotifications(
	w http.ResponseWriter,
	r *http.Request,
) {
	id, err := parseParamInt(r, "id")
	if err != nil {
		RespondError(w, http.StatusBadRequest, invalidProjectIDMessage)
		return
	}

	project, err := h.repo.Queries.GetProject(r.Context(), id)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			RespondError(w, http.StatusNotFound, projectNotFoundMessage)
			return
		}
		RespondError(w, http.StatusInternalServerError, err.Error())
		return
	}

	RespondJSON(w, http.StatusOK, toProjectNotificationResponse(project))
}

// swagger:route PUT /projects/{id}/notifications projects updateProjectNotifications
//
// Update project notification settings.
// Recipients must be comma-separated bare addresses without control characters.
// Invalid recipients return 422. Invalid notification URLs return 400.
// An omitted or empty Gotify token is retained only for an unchanged Gotify URL.
// Changing or removing the URL clears the token unless a replacement is supplied.
// Explicit credential clear flags take precedence over replacements.
//
//	Consumes:
//	- application/json
//
//	Produces:
//	- application/json
//
//
//	Security:
//	  bearer:
//
//	Responses:
//	  413: body:RequestEntityTooLargeError
//	  200: body:ProjectNotificationResponse
//	  400: body:BadRequestError
//	  422: body:ValidationError
//	  401: body:UnauthorizedError
//	  404: body:NotFoundError
//	  500: body:ServerError
func (h *ProjectHandler) UpdateProjectNotifications(
	w http.ResponseWriter,
	r *http.Request,
) {
	id, err := parseParamInt(r, "id")
	if err != nil {
		RespondError(w, http.StatusBadRequest, invalidProjectIDMessage)
		return
	}

	var req projectNotificationsRequest
	if !readJSONBool(w, r, &req) {
		return
	}

	params, err := handler.PrepareNotificationSettings(
		handler.NotificationSettingsInput{
			SlackWebhookURL:        req.SlackWebhookURL,
			NotifyEmails:           req.NotifyEmails,
			GotifyURL:              trimSpace(req.GotifyURL),
			GotifyToken:            trimSpace(req.GotifyToken),
			DiscordWebhookURL:      req.DiscordWebhookURL,
			ClearSlackWebhookURL:   req.ClearSlackWebhookURL,
			ClearGotifyToken:       req.ClearGotifyToken,
			ClearDiscordWebhookURL: req.ClearDiscordWebhookURL,
		},
	)
	if err != nil {
		status := http.StatusBadRequest
		if errors.Is(err, notify.ErrInvalidRecipients) {
			status = http.StatusUnprocessableEntity
		}
		RespondError(w, status, err.Error())
		return
	}

	err = h.repo.UpdateProjectNotifications(
		r.Context(),
		db.UpdateProjectNotificationsParams{
			ClearSlackWebhookUrl:   params.ClearSlackWebhookUrl,
			ClearGotifyToken:       params.ClearGotifyToken,
			ClearDiscordWebhookUrl: params.ClearDiscordWebhookUrl,
			SlackWebhookUrl:        params.SlackWebhookUrl,
			NotifyEmails:           params.NotifyEmails,
			GotifyUrl:              params.GotifyUrl,
			GotifyToken:            params.GotifyToken,
			DiscordWebhookUrl:      params.DiscordWebhookUrl,
			ID:                     id,
		},
	)
	if errors.Is(err, sql.ErrNoRows) {
		RespondError(w, http.StatusNotFound, projectNotFoundMessage)
		return
	}
	if err != nil {
		RespondError(
			w,
			http.StatusInternalServerError,
			"could not save notification settings",
		)
		return
	}

	project, err := h.repo.Queries.GetProject(r.Context(), id)
	if err != nil {
		RespondError(w, http.StatusInternalServerError, err.Error())
		return
	}

	RespondJSON(w, http.StatusOK, toProjectNotificationResponse(project))
}

func (h *ProjectHandler) authorizeLifecycle(
	w http.ResponseWriter,
	r *http.Request,
	projectID, lifecycleID int64,
) bool {
	err := handler.AuthorizeLifecycleSelection(
		r.Context(), h.repo, projectID, lifecycleID,
	)
	if err == nil {
		return true
	}
	if errors.Is(err, handler.ErrLifecycleAssignmentForbidden) ||
		errors.Is(err, handler.ErrLifecycleRemovalForbidden) {
		RespondError(w, http.StatusForbidden, err.Error())
	} else {
		RespondError(
			w,
			http.StatusInternalServerError,
			"Could not check lifecycle access",
		)
	}
	return false
}
