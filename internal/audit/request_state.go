package audit

import (
	"database/sql"
	"net/http"

	"durpdeploy/internal/db"
	"durpdeploy/internal/provenance"
	"durpdeploy/internal/repository"

	agentproto "github.com/DeveloperDurp/durpdeploy-agent/protocol"
)

type requestStateKey struct{}

type requestState struct {
	libraryTemplate      *repository.LibraryApplyResult
	releaseID            int64
	releaseSource        *provenance.Source
	stepSelection        *repository.FrozenStepSelection
	gitImportSHA         string
	gitImportConfirmed   bool
	projectGroupChange   map[string]any
	accessGroupChange    map[string]any
	lifecycleStagePolicy map[string]any
	projectAutoDeploy    map[string]any
	stepRetry            map[string]any
	deletedRunbook       db.Runbook
	suppress             bool
	overridden           *actionOverride
	agentLabel           string
	agentEnvironmentID   int64
	agentActor           agentproto.AgentID
	argoGrantID          string
	argoEnvironmentID    int64
	argoConfigSaved      bool
	metricsSettingsSaved bool
	windowChanged        bool
	tokenID              string
	tokenScope           repository.TokenScope
	previousTokenScope   *repository.TokenScope
	executionDetails     map[string]any
	rolloutProjectID     int64
	rolloutID            int64
	targetUserID         int64
}

// SetTargetUser records the target user ID for admin-on-behalf-of mutations.
func SetTargetUser(r *http.Request, targetID int64) {
	if state, ok := r.Context().Value(requestStateKey{}).(*requestState); ok {
		state.targetUserID = targetID
	}
}

// SetRolloutTarget records the rollout entity ID and project context for
// rollout creation and control actions so audit entries target the rollout
// rather than the parent project.
func SetRolloutTarget(r *http.Request, projectID, rolloutID int64) {
	if state, ok := r.Context().Value(requestStateKey{}).(*requestState); ok {
		state.rolloutProjectID = projectID
		state.rolloutID = rolloutID
	}
}

// SetReleaseProvenance supplies only persisted public source metadata.
func SetReleaseProvenance(r *http.Request, release db.Release) {
	if state, ok := r.Context().Value(requestStateKey{}).(*requestState); ok {
		source := provenance.FromRelease(release)
		state.releaseID = release.ID
		state.releaseSource = &source
	}
}

// SetStepRetryProvenance records non-secret step-retry lineage metadata.
func SetStepRetryProvenance(
	r *http.Request,
	sourceID, rootID, childID, stepIndex, retrySequence int64,
	agentID string,
) {
	if state, ok := r.Context().Value(requestStateKey{}).(*requestState); ok {
		entry := map[string]any{
			"source_deployment_id": sourceID,
			"root_deployment_id":   rootID,
			"child_deployment_id":  childID,
			"step_index":           stepIndex,
			"retry_sequence":       retrySequence,
		}
		if agentID != "" {
			entry["agent_id"] = agentID
		}
		state.stepRetry = entry
	}
}

// SetDeploymentStepSelection records non-secret step selection metadata.
func SetDeploymentStepSelection(
	r *http.Request,
	selection repository.FrozenStepSelection,
) {
	if state, ok := r.Context().Value(requestStateKey{}).(*requestState); ok {
		copySelection := selection
		state.stepSelection = &copySelection
	}
}

// SetReleaseGitImport records atomic Git approval metadata on release creation.
func SetReleaseGitImport(
	r *http.Request,
	commitSHA string,
	confirmedReplacement bool,
) {
	if state, ok := r.Context().Value(requestStateKey{}).(*requestState); ok {
		state.gitImportSHA = commitSHA
		state.gitImportConfirmed = confirmedReplacement
	}
}

// SetAccessGroupChange marks a committed access-group, membership, mapping, or
// project-assignment mutation so denied HTMX 200 toasts are not audited as writes.
func SetAccessGroupChange(r *http.Request, details map[string]any) {
	if state, ok := r.Context().Value(requestStateKey{}).(*requestState); ok {
		state.accessGroupChange = details
	}
}

// SetProjectGroupChange supplies non-secret group metadata to the audit middleware.
func SetProjectGroupChange(
	r *http.Request,
	id int64,
	name string,
	groupID *int64,
) {
	if state, ok := r.Context().Value(requestStateKey{}).(*requestState); ok {
		state.projectGroupChange = map[string]any{
			"id":       id,
			"name":     name,
			"group_id": groupID,
		}
	}
}

// SetLifecycleStagePolicy records persisted lifecycle stage policy fields in audit details.
func SetLifecycleStagePolicy(r *http.Request, stage db.LifecycleStage) {
	if state, ok := r.Context().Value(requestStateKey{}).(*requestState); ok {
		state.lifecycleStagePolicy = map[string]any{
			"stage_id":          stage.ID,
			"lifecycle_id":      stage.LifecycleID,
			"environment_id":    stage.EnvironmentID,
			"sort_order":        stage.SortOrder,
			"requires_approval": stage.RequiresApproval != 0,
			"auto_deploy":       stage.AutoDeploy != 0,
		}
	}
}

func SetProjectDeploymentPolicy(r *http.Request, project db.Project) {
	if state, ok := r.Context().Value(requestStateKey{}).(*requestState); ok {
		state.projectAutoDeploy = map[string]any{
			"project_id":           project.ID,
			"auto_deploy_disabled": project.AutoDeployDisabled != 0,
			"auto_promote":         project.AutoPromote != 0,
		}
	}
}

// SetTokenChange records only non-secret token identifiers and grants.
func SetTokenChange(r *http.Request, id string, grant repository.TokenScope,
	previous *repository.TokenScope,
) {
	if state, ok := r.Context().Value(requestStateKey{}).(*requestState); ok {
		state.tokenID = id
		state.tokenScope = grant
		state.previousTokenScope = previous
	}
}

// SetRunbookExecutionAudit records non-secret runbook execution metadata.
func SetRunbookExecutionAudit(
	r *http.Request,
	projectID, runbookID, versionID, environmentID, executionID int64,
) {
	if state, ok := r.Context().Value(requestStateKey{}).(*requestState); ok {
		state.executionDetails = map[string]any{
			"project_id":     projectID,
			"runbook_id":     runbookID,
			"version_id":     versionID,
			"environment_id": environmentID,
			"execution_id":   executionID,
		}
	}
}

// SetDeploymentExecutionAudit records non-secret deployment execution metadata.
func SetDeploymentExecutionAudit(
	r *http.Request,
	projectID, releaseID, environmentID, deploymentID int64,
) {
	if state, ok := r.Context().Value(requestStateKey{}).(*requestState); ok {
		state.executionDetails = map[string]any{
			"project_id":     projectID,
			"release_id":     releaseID,
			"environment_id": environmentID,
			"deployment_id":  deploymentID,
		}
	}
}

type requestOutcome struct {
	status int
	action string
	reason string
}

// SetSecretExportScope records the exported scope without secret values.
func SetSecretExportScope(r *http.Request, scope string, id int64) {
	if state, ok := r.Context().Value(requestStateKey{}).(*requestState); ok {
		state.overridden = &actionOverride{
			action:     "export_secrets",
			entityType: scope,
			entityID:   sql.NullInt64{Int64: id, Valid: true},
		}
	}
}

// SetAgentActor retains the mTLS identity for the middleware audit.
func SetAgentActor(r *http.Request, agentID agentproto.AgentID) {
	if state, ok := r.Context().Value(requestStateKey{}).(*requestState); ok {
		state.agentActor = agentID
	}
}

// SetAgentAssignment retains parsed JSON values for the middleware audit.
func SetAgentAssignment(r *http.Request, label string, environmentID int64) {
	if state, ok := r.Context().Value(requestStateKey{}).(*requestState); ok {
		state.agentLabel = label
		state.agentEnvironmentID = environmentID
	}
}

type actionOverride struct {
	action     string
	entityType string
	entityID   sql.NullInt64
	reason     string
}

// SetProjectTemplateResult lets middleware audit the newly created identity.
func SetProjectTemplateResult(
	r *http.Request,
	action, entity string,
	id int64,
) {
	if state, ok := r.Context().Value(requestStateKey{}).(*requestState); ok {
		state.overridden = &actionOverride{action: action, entityType: entity,
			entityID: sql.NullInt64{Int64: id, Valid: true}}
	}
}

// SetArgoPackagePreparation records a plan created from the shared Deploy form.
func SetArgoPackagePreparation(r *http.Request, projectID int64) {
	if state, ok := r.Context().Value(requestStateKey{}).(*requestState); ok {
		state.overridden = &actionOverride{
			action:     "prepare_argocd_application",
			entityType: "project",
			entityID:   sql.NullInt64{Int64: projectID, Valid: true},
		}
	}
}

// SetArgoTargetAuthorization records a grant created while saving a target.
func SetArgoTargetAuthorization(
	r *http.Request,
	connection repository.ArgoConnection,
) {
	if state, ok := r.Context().Value(requestStateKey{}).(*requestState); ok {
		state.argoGrantID = connection.GrantID
		state.argoEnvironmentID = connection.EnvironmentID
		state.overridden = &actionOverride{
			action: "authorize_argocd_target", entityType: "project",
			entityID: sql.NullInt64{Int64: connection.ProjectID, Valid: true},
		}
	}
}

// SetArgoConfigSaved distinguishes a save from a project permission toast.
func SetArgoConfigSaved(r *http.Request) {
	if state, ok := r.Context().Value(requestStateKey{}).(*requestState); ok {
		state.argoConfigSaved = true
	}
}

// SetMetricsSettingsSaved distinguishes a confirmed metrics toggle save from
// an HTMX 200 permission-denial toast.
func SetMetricsSettingsSaved(r *http.Request) {
	if state, ok := r.Context().Value(requestStateKey{}).(*requestState); ok {
		state.metricsSettingsSaved = true
	}
}

// SetWindowChanged distinguishes a committed change from an HTMX permission toast.
func SetWindowChanged(r *http.Request) {
	if state, ok := r.Context().Value(requestStateKey{}).(*requestState); ok {
		state.windowChanged = true
	}
}

func Suppress(r *http.Request) {
	if state, ok := r.Context().Value(requestStateKey{}).(*requestState); ok {
		state.suppress = true
	}
}

func SetMFAAdminReset(r *http.Request, targetID int64, reason string) {
	if state, ok := r.Context().Value(requestStateKey{}).(*requestState); ok {
		state.overridden = &actionOverride{
			action:     "mfa_admin_reset",
			entityType: "admin_reset",
			entityID:   sql.NullInt64{Int64: targetID, Valid: true},
			reason:     reason,
		}
	}
}
