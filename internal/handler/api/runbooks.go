package api

import (
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"strings"

	"durpdeploy/internal/agentexecution"
	"durpdeploy/internal/artifact"
	"durpdeploy/internal/containerenv"
	"durpdeploy/internal/db"
	"durpdeploy/internal/handler"
	"durpdeploy/internal/interpreter"
	"durpdeploy/internal/repository"
	"durpdeploy/internal/runner"
	"durpdeploy/internal/stepdefinition"
)

const runbookNotFoundMessage = "Runbook not found"

type RunbookHandler struct {
	repo   *repository.Repository
	runner *runner.DeploymentRunner
}

func NewRunbookHandler(
	repo *repository.Repository,
	r *runner.DeploymentRunner,
) *RunbookHandler {
	return &RunbookHandler{repo: repo, runner: r}
}

// swagger:route GET /projects/{id}/runbooks runbooks listRunbooks
// List project runbooks.
//
// Responses:
// 200: body:RunbookListResponse
// 404: body:NotFoundError
func (h *RunbookHandler) List(w http.ResponseWriter, r *http.Request) {
	projectID, ok := requireExistingProject(w, r, h.repo)
	if !ok {
		return
	}
	items, err := h.repo.Queries.ListRunbooks(r.Context(), projectID)
	if err != nil {
		RespondError(w, http.StatusInternalServerError, "Cannot list runbooks")
		return
	}
	RespondJSON(w, http.StatusOK, items)
}

// swagger:route GET /projects/{id}/runbooks/{runbookId} runbooks getRunbook
// Read a runbook and its saved versions.
//
// Responses:
// 200: body:RunbookDetailResponse
func (h *RunbookHandler) Get(w http.ResponseWriter, r *http.Request) {
	projectID, ok := requireProjectFromContext(w, r)
	if !ok {
		return
	}
	id, ok := parseIDParam(w, r, "runbookId")
	if !ok {
		return
	}
	book, err := h.repo.Queries.GetRunbook(r.Context(), db.GetRunbookParams{
		ID: id, ProjectID: projectID,
	})
	if errors.Is(err, sql.ErrNoRows) {
		RespondError(w, http.StatusNotFound, runbookNotFoundMessage)
		return
	}
	if err != nil {
		RespondError(w, http.StatusInternalServerError, "Cannot read runbook")
		return
	}
	versions, err := h.repo.Queries.ListRunbookVersions(r.Context(), id)
	if err != nil {
		RespondError(w, http.StatusInternalServerError, "Cannot list versions")
		return
	}
	RespondJSON(w, http.StatusOK, struct {
		Runbook  db.Runbook          `json:"runbook"`
		Versions []db.RunbookVersion `json:"versions"`
	}{book, versions})
}

// swagger:route GET /projects/{id}/runbooks/{runbookId}/versions/{versionId} runbooks getRunbookVersion
// Read an immutable runbook version.
//
// Responses:
// 200: body:RunbookVersionResponse
func (h *RunbookHandler) Version(w http.ResponseWriter, r *http.Request) {
	projectID, ok := requireProjectFromContext(w, r)
	if !ok {
		return
	}
	id, ok := parseIDParam(w, r, "runbookId")
	if !ok {
		return
	}
	versionID, ok := parseIDParam(w, r, "versionId")
	if !ok {
		return
	}
	if _, err := h.repo.Queries.GetRunbook(r.Context(), db.GetRunbookParams{
		ID: id, ProjectID: projectID,
	}); err != nil {
		RespondError(w, http.StatusNotFound, runbookNotFoundMessage)
		return
	}
	version, err := h.repo.Queries.GetRunbookVersion(
		r.Context(),
		db.GetRunbookVersionParams{
			ID: versionID, RunbookID: id,
		},
	)
	if err != nil {
		RespondError(w, http.StatusNotFound, "Version not found")
		return
	}
	release, err := h.repo.Queries.GetRelease(r.Context(), version.ReleaseID)
	if err != nil {
		RespondError(w, http.StatusInternalServerError, "Cannot read version")
		return
	}
	pin, pinErr := h.repo.Queries.GetReleaseArtifact(
		r.Context(),
		version.ReleaseID,
	)
	if pinErr != nil && !errors.Is(pinErr, sql.ErrNoRows) {
		RespondError(w, 500, "Cannot read artifact pin")
		return
	}
	var artifactPin *releaseArtifactResponse
	if pinErr == nil {
		value := publicReleaseArtifact(pin)
		artifactPin = &value
	}
	RespondJSON(w, http.StatusOK, struct {
		Version  db.RunbookVersion        `json:"version"`
		Steps    json.RawMessage          `json:"steps"`
		Artifact *releaseArtifactResponse `json:"artifact"`
	}{version, json.RawMessage(release.StepsJson), artifactPin})
}

// swagger:route PUT /projects/{id}/runbooks/{runbookId} runbooks saveRunbookVersion
// Save the next immutable version of a runbook.
//
// Consumes:
// - application/json
//
// Responses:
// 413: body:RequestEntityTooLargeError
// 201: body:RunbookSaveResponse
// 400: body:BadRequestError
// 409: body:ConflictError
// 422: body:ValidationError
func (h *RunbookHandler) Save(w http.ResponseWriter, r *http.Request) {
	projectID, ok := requireProjectFromContext(w, r)
	if !ok {
		return
	}
	var req runbookSaveRequest
	if !readJSONBool(w, r, &req) {
		return
	}
	req.Name = strings.TrimSpace(req.Name)
	if len(req.Steps) == 0 || (r.Method == http.MethodPost && req.Name == "") {
		RespondError(
			w,
			http.StatusUnprocessableEntity,
			"Name and steps are required",
		)
		return
	}
	for i := range req.Steps {
		if !h.validateRunbookStep(w, r, projectID, &req.Steps[i]) {
			return
		}
		req.Steps[i].SortOrder = int64(i)
	}
	steps, err := json.Marshal(req.Steps)
	if err != nil {
		RespondError(w, http.StatusInternalServerError, "Cannot encode steps")
		return
	}
	var id int64
	if r.Method != http.MethodPost {
		id, ok = parseIDParam(w, r, "runbookId")
		if !ok {
			return
		}
	}
	book, version, err := h.repo.SaveRunbook(
		r.Context(),
		repository.RunbookSave{
			ProjectID: projectID, RunbookID: id, Name: req.Name,
			Description: req.Description, StepsJSON: string(steps),
			ArtifactReleaseID: req.ArtifactReleaseID,
			KeepArtifactPin:   req.KeepArtifactPin,
		},
	)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		RespondError(w, http.StatusNotFound, runbookNotFoundMessage)
	case errors.Is(err, repository.ErrGitManaged):
		RespondError(w, http.StatusConflict, repository.ErrGitManaged.Error())
	case isUniqueViolation(err):
		RespondError(
			w,
			http.StatusConflict,
			"Runbook name or version already exists",
		)
	case errors.Is(err, artifact.ErrInvalid),
		errors.Is(err, containerenv.ErrReserved),
		errors.Is(err, repository.ErrArtifactPathReserved):
		artifactError(w, err)
	case err != nil:
		RespondError(w, http.StatusInternalServerError, "Cannot save runbook")
	default:
		RespondJSON(w, http.StatusCreated, struct {
			Runbook db.Runbook        `json:"runbook"`
			Version db.RunbookVersion `json:"version"`
		}{book, version})
	}
}

func (h *RunbookHandler) validateRunbookStep(
	w http.ResponseWriter,
	r *http.Request,
	projectID int64,
	step *runbookStep,
) bool {
	step.Name = strings.TrimSpace(step.Name)
	if err := agentexecution.ValidateLimitsWithPolicy(step.TimeoutSeconds, step.MaxRetries, h.repo.ResourceLimits().Execution); err != nil {
		RespondError(w, http.StatusUnprocessableEntity, err.Error())
		return false
	}
	if step.Name == "" ||
		step.Kind != stepdefinition.AnsibleKind &&
			strings.TrimSpace(step.ScriptBody) == "" {
		RespondError(
			w,
			http.StatusUnprocessableEntity,
			"Invalid runbook step",
		)
		return false
	}
	if err := (stepdefinition.Definition(*step)).ValidateWrite(); err != nil {
		RespondError(w, http.StatusUnprocessableEntity, err.Error())
		return false
	}
	if step.Ansible != nil {
		if err := h.repo.ValidateAnsibleReferences(r.Context(), projectID, step.Ansible); err != nil {
			RespondError(w, http.StatusUnprocessableEntity, err.Error())
			return false
		}
	}
	selected := ""
	var err error
	if step.Kind != stepdefinition.AnsibleKind {
		selected, err = interpreter.Validate(step.Interpreter)
	}
	if err != nil {
		RespondError(w, http.StatusUnprocessableEntity, err.Error())
		return false
	}
	step.Interpreter = selected
	target, selectors, valid := validatePlacement(
		w, r, h.repo, step.ExecutionTarget, step.AgentSelectors,
	)
	if !valid {
		return false
	}
	step.ExecutionTarget = target
	if err := artifact.ValidateGateConfig(
		target,
		step.NetworkMode,
		step.ApprovalArtifactPath,
		step.ApprovalReviewPath,
		step.ApprovalReviewFormat,
		step.SkipApprovalWhenNoChanges,
	); err != nil || step.ApprovalArtifactPath != "" ||
		step.SkipApprovalWhenNoChanges {
		RespondError(
			w,
			http.StatusUnprocessableEntity,
			"Runbooks do not support artifact gates; invalid network configuration",
		)
		return false
	}
	step.AgentSelectors = selectors
	config := agentexecution.Config{
		Target: target, Mode: step.AgentExecutionMode,
		Image: step.ContainerImage, VariableNames: step.VariableNames,
	}
	if message := handler.ValidateStepExecutionConfig(config); message != "" {
		status := http.StatusUnprocessableEntity
		if step.ContainerImage != "" &&
			!handler.ValidContainerImage(step.ContainerImage) {
			status = http.StatusBadRequest
		}
		RespondError(w, status, strings.ToLower(message[:1])+message[1:])
		return false
	}
	if step.AgentExecutionMode == "" {
		step.AgentExecutionMode = "host"
	}
	return true
}

// swagger:route POST /projects/{id}/runbooks runbooks createRunbook
// Create a runbook and its first immutable version.
//
// Consumes:
// - application/json
//
// Responses:
// 413: body:RequestEntityTooLargeError
// 201: body:RunbookSaveResponse
// 400: body:BadRequestError
// 409: body:ConflictError
// 422: body:ValidationError
func (h *RunbookHandler) Create(w http.ResponseWriter, r *http.Request) {
	h.Save(w, r)
}
