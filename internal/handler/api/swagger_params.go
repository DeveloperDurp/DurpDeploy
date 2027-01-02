// allow: SIZE_OK — swagger parameter structs for the generated OpenAPI spec.
package api

// swagger:parameters deleteVariable
//
//nolint:unused // Used by Swagger specification generation.
type deleteVariableResetParam struct {
	// Set to inherit to remove every project value with this name and scope,
	// including legacy duplicate unscoped rows. Other scopes are retained.
	// in: query
	// enum: inherit
	Reset string `json:"reset"`
}

// ID path parameter. Linked to every operation whose path contains an {id} segment.
// swagger:parameters addLifecycleStage addMember adminCreateUserToken adminDeleteUser adminGetUser adminGetUserPreferences adminListUserTokens adminRevokeUserToken adminUpdateUser adminUpdateUserPreferences adminUpdateUserTokenScope approveDeployment cancelDeployment cancelRollout createDeployment createRelease createRollout createSchedule createStep createVariable deleteEnvironment deleteLifecycle deleteLifecycleStage deleteProject deleteRelease deleteSchedule deleteStep deleteTemplate deleteVariable deploymentEvents exportLogs getDeployment getDeploymentStatus getEnvironment getLifecycle getLog getProject getProjectNotifications getRelease getReleaseDeploymentTargets getRollout getSchedule getStep getTemplate getTemplateHistory getVariable listDeploymentLogs listDeployments listMembers listReleases listRollouts listSchedules listSteps listVariables pauseRollout redeployDeployment redeployRollout refreshRelease removeMember reorderLifecycleStages reorderSteps resumeRollout retryDeployment saveLifecycle streamLogs templatesPicker toggleSchedule updateEnvironment updateLifecycleStage updateMemberRole updateProject updateProjectNotifications updateSchedule updateStep updateTemplate updateVariable listRunbooks previewGitRunbooks importGitRunbooks exportGitRunbooks pushGitRunbooksExport createRunbook getRunbook deleteRunbook saveRunbookVersion getRunbookVersion executeRunbook listRunbookExecutions getRunbookExecution listRunbookLogs streamRunbookLogs cancelRunbookExecution approveRunbookExecution retryRunbookExecution listRunbookSchedules createRunbookSchedule disableRunbookSchedule pauseRunbookSchedule resumeRunbookSchedule getDeploymentVerification previewRollback rollbackDeployment getEnvironmentWindows setEnvironmentWindows deleteEnvironmentWindows getProjectWindows setProjectWindows deleteProjectWindows runDeploymentNow
//
//nolint:unused // Used by Swagger specification generation.
type idPathParam struct {
	// The resource ID.
	//
	// in: path
	// required: true
	ID int64 `json:"id"`
}

// swagger:parameters getRunbook deleteRunbook saveRunbookVersion getRunbookVersion executeRunbook listRunbookSchedules createRunbookSchedule disableRunbookSchedule pauseRunbookSchedule resumeRunbookSchedule
//
//nolint:unused // Used by Swagger specification generation.
type runbookIDPathParam struct {
	// in: path
	// required: true
	RunbookID int64 `json:"runbookId"`
}

// swagger:parameters getRunbookExecution listRunbookLogs streamRunbookLogs cancelRunbookExecution approveRunbookExecution retryRunbookExecution
//
//nolint:unused // Used by Swagger specification generation.
type runbookExecutionIDPathParam struct {
	// in: path
	// required: true
	ExecutionID int64 `json:"executionId"`
}

// swagger:parameters getRunbookVersion
//
//nolint:unused // Used by Swagger specification generation.
type runbookVersionIDPathParam struct {
	// in: path
	// required: true
	VersionID int64 `json:"versionId"`
}

// swagger:parameters getRollout pauseRollout resumeRollout redeployRollout cancelRollout
//
//nolint:unused // Used by Swagger specification generation.
type rolloutIDPathParam struct {
	// The rollout ID.
	//
	// in: path
	// required: true
	RolloutID int64 `json:"rolloutId"`
}

// swagger:parameters resumeRollout
//
//nolint:unused // Used by Swagger specification generation.
type resumeRolloutQueryParam struct {
	// Reject a stale promotion if the rollout revision changed.
	// in: query
	// minimum: 1
	Revision int64 `json:"revision"`
}

// swagger:parameters redeployRollout
//
//nolint:unused // Used by Swagger specification generation.
type redeployRolloutQueryParams struct {
	// The current rollout revision.
	// in: query
	// required: true
	// minimum: 1
	Revision int64 `json:"revision"`
	// The ID of a successful or skipped rollout stage.
	// in: query
	// required: true
	// minimum: 1
	StageID int64 `json:"stage_id"`
}

// swagger:parameters createRollout
//
//nolint:unused // Used by Swagger specification generation.
type createRolloutBodyParam struct {
	// in: body
	// required: true
	Body rolloutCreateRequest
}

// swagger:parameters disableRunbookSchedule pauseRunbookSchedule resumeRunbookSchedule
//
//nolint:unused // Used by Swagger specification generation.
type runbookScheduleIDPathParam struct {
	// in: path
	// required: true
	ScheduleID int64 `json:"scheduleId"`
}

// stepId path parameter.
// swagger:parameters getStep updateStep deleteStep
//
//nolint:unused // Used by Swagger specification generation.
type stepIDPathParam struct {
	// The step ID.
	//
	// in: path
	// required: true
	StepID int64 `json:"stepId"`
}

// relId path parameter.
// swagger:parameters getRelease getReleaseDeploymentTargets refreshRelease deleteRelease
//
//nolint:unused // Used by Swagger specification generation.
type relIDPathParam struct {
	// The release ID.
	//
	// in: path
	// required: true
	RelID int64 `json:"relId"`
}

// swagger:parameters getReleaseDeploymentTargets
//
//nolint:unused // Used by Swagger specification generation.
type releaseDeploymentTargetsQueryParam struct {
	// Optional deployment operation filter. Omit to auto-detect ArgoCD vs script.
	// in: query
	// enum: script,argocd
	Operation string `json:"operation"`
}

// schedId path parameter.
// swagger:parameters getSchedule updateSchedule deleteSchedule toggleSchedule
//
//nolint:unused // Used by Swagger specification generation.
type schedIDPathParam struct {
	// The schedule ID.
	//
	// in: path
	// required: true
	SchedID int64 `json:"schedId"`
}

// varId path parameter.
// swagger:parameters getVariable updateVariable deleteVariable
//
//nolint:unused // Used by Swagger specification generation.
type varIDPathParam struct {
	// The variable ID.
	//
	// in: path
	// required: true
	VarID int64 `json:"varId"`
}

// depId path parameter — kept for backward compatibility with the
// previously-documented /projects/{id}/deployments/{depId}/... URL
// family. The router no longer serves that family, so the parameter
// is not currently linked to any operation. Re-add the swagger:parameters
// line if/when a project-scoped route is mounted.
//
//nolint:unused // Used by Swagger specification generation.
type depIDPathParam struct {
	// The deployment ID.
	//
	// in: path
	// required: true
	DepID int64 `json:"depId"`
}

// logId path parameter.
// swagger:parameters getLog
//
//nolint:unused // Used by Swagger specification generation.
type logIDPathParam struct {
	// The log entry ID.
	//
	// in: path
	// required: true
	LogID int64 `json:"logId"`
}

// userId path parameter.
// swagger:parameters removeMember updateMemberRole
//
//nolint:unused // Used by Swagger specification generation.
type userIDPathParam struct {
	// The user ID.
	//
	// in: path
	// required: true
	UserID int64 `json:"userId"`
}

// stageId path parameter.
// swagger:parameters updateLifecycleStage deleteLifecycleStage
//
//nolint:unused // Used by Swagger specification generation.
type stageIDPathParam struct {
	// The lifecycle stage ID.
	//
	// in: path
	// required: true
	StageID int64 `json:"stageId"`
}

// tokenId path parameter.
// swagger:parameters revokeToken revokeAnyToken updateTokenScope
//
//nolint:unused // Used by Swagger specification generation.
type tokenIDPathParam struct {
	// The API token ID.
	//
	// in: path
	// required: true
	TokenID string `json:"id"`
}

// swagger:parameters getAgent retryPairAgent revokeAgent deleteAgent drainAgent resumeAgent addAgentLabel deleteAgentLabel addAgentEnvironment deleteAgentEnvironment
//
//nolint:unused // Used by Swagger specification generation.
type agentIDPathParam struct {
	// in: path
	// required: true
	ID string `json:"id"`
}

// Body parameter structs.

// swagger:parameters createProject
//
//nolint:unused // Used by Swagger specification generation.
type createProjectBodyParam struct {
	// in: body
	// required: true
	Body swaggerCreateProjectRequest `json:"body"`
}

// swagger:parameters updateProject
//
//nolint:unused // Used by Swagger specification generation.
type projectBodyParam struct {
	// in: body
	// required: true
	Body swaggerProjectRequest `json:"body"`
}

// swagger:parameters updateProjectNotifications
//
//nolint:unused // Used by Swagger specification generation.
type projectNotificationBodyParam struct {
	// in: body
	// required: true
	Body swaggerProjectNotificationRequest `json:"body"`
}

// swagger:parameters updateNotificationSettings
//
//nolint:unused // Used by Swagger specification generation.
type globalNotificationBodyParam struct {
	// in: body
	// required: true
	Body swaggerGlobalNotificationRequest `json:"body"`
}

// swagger:parameters createEnvironment updateEnvironment
//
//nolint:unused // Used by Swagger specification generation.
type environmentBodyParam struct {
	// in: body
	// required: true
	Body swaggerEnvironmentRequest `json:"body"`
}

// swagger:parameters createLifecycle saveLifecycle
//
//nolint:unused // Used by Swagger specification generation.
type lifecycleBodyParam struct {
	// in: body
	// required: true
	Body swaggerLifecycleRequest `json:"body"`
}

// swagger:parameters addLifecycleStage updateLifecycleStage
//
//nolint:unused // Used by Swagger specification generation.
type lifecycleStageBodyParam struct {
	// in: body
	// required: true
	Body swaggerLifecycleStageRequest `json:"body"`
}

// swagger:parameters reorderLifecycleStages
//
//nolint:unused // Used by Swagger specification generation.
type reorderStagesBodyParam struct {
	// in: body
	// required: true
	Body swaggerReorderStagesRequest `json:"body"`
}

// swagger:parameters createStep updateStep
//
//nolint:unused // Used by Swagger specification generation.
type stepBodyParam struct {
	// in: body
	// required: true
	Body swaggerStepRequest `json:"body"`
}

// swagger:parameters reorderSteps
//
//nolint:unused // Used by Swagger specification generation.
type reorderStepsBodyParam struct {
	// in: body
	// required: true
	Body swaggerReorderStepsRequest `json:"body"`
}

// swagger:parameters createTemplate updateTemplate
//
//nolint:unused // Used by Swagger specification generation.
type stepTemplateBodyParam struct {
	// in: body
	// required: true
	Body swaggerStepTemplateRequest `json:"body"`
}

// swagger:parameters createVariable updateVariable
//
//nolint:unused // Used by Swagger specification generation.
type variableBodyParam struct {
	// in: body
	// required: true
	Body swaggerVariableRequest `json:"body"`
}

// swagger:parameters createRelease
//
//nolint:unused // Used by Swagger specification generation.
type releaseBodyParam struct {
	// in: body
	// required: true
	Body swaggerReleaseRequest `json:"body"`
}

// swagger:parameters createDeployment
//
//nolint:unused // Used by Swagger specification generation.
type deploymentBodyParam struct {
	// in: body
	// required: true
	Body swaggerDeploymentScheduleRequest `json:"body"`
}

// swagger:parameters createSchedule updateSchedule
//
//nolint:unused // Used by Swagger specification generation.
type scheduleBodyParam struct {
	// in: body
	// required: true
	Body swaggerScheduleRequest `json:"body"`
}

// swagger:parameters addMember
//
//nolint:unused // Used by Swagger specification generation.
type projectMemberBodyParam struct {
	// in: body
	// required: true
	Body swaggerProjectMemberRequest `json:"body"`
}

// swagger:parameters updateMemberRole
//
//nolint:unused // Used by Swagger specification generation.
type projectMemberRoleBodyParam struct {
	// in: body
	// required: true
	Body swaggerProjectMemberRoleRequest `json:"body"`
}

// swagger:parameters adminCreateUser adminUpdateUser
//
//nolint:unused // Used by Swagger specification generation.
type userBodyParam struct {
	// in: body
	// required: true
	Body swaggerUserRequest `json:"body"`
}

// swagger:parameters pairAgent retryPairAgent
//
//nolint:unused // Used by Swagger specification generation.
type pairAgentBodyParam struct {
	// in: body
	// required: true
	Body swaggerPairAgentRequest `json:"body"`
}

// swagger:parameters addAgentEnvironment deleteAgentEnvironment
//
//nolint:unused // Used by Swagger specification generation.
type agentEnvironmentBodyParam struct {
	// in: body
	// required: true
	Body swaggerAgentEnvironmentRequest `json:"body"`
}

// swagger:parameters addAgentLabel deleteAgentLabel
//
//nolint:unused // Used by Swagger specification generation.
type agentLabelBodyParam struct {
	// in: body
	// required: true
	Body swaggerAgentLabelRequest `json:"body"`
}

// swagger:parameters adminRevokeUserToken adminUpdateUserTokenScope
//
//nolint:unused // Used by Swagger specification generation.
type adminUserTokenIDPathParam struct {
	// The API token UUID.
	//
	// in: path
	// required: true
	TokenID string `json:"tokenId"`
}

// swagger:parameters createToken adminCreateUserToken
//
//nolint:unused // Used by Swagger specification generation.
type createTokenBodyParam struct {
	// in: body
	// required: true
	Body swaggerCreateTokenRequest `json:"body"`
}

// swagger:parameters updateTokenScope adminUpdateUserTokenScope
//
//nolint:unused // Used by Swagger specification generation.
type updateTokenScopeBodyParam struct {
	// in: body
	// required: true
	Body swaggerTokenScopeResponse `json:"body"`
}

// Query parameter structs.

// swagger:parameters listAllDeployments
//
//nolint:unused // Used by Swagger specification generation.
type listAllDeploymentsQueryParam struct {
	// Literal case-insensitive search of project, environment, release, or note. Maximum 1000 bytes.
	// in: query
	Q string `json:"q"`
	// in: query
	ProjectID int64 `json:"project_id"`
	// in: query
	EnvID int64 `json:"env_id"`
	// in: query
	Status string `json:"status"`
	// in: query
	From int64 `json:"from"`
	// in: query
	To int64 `json:"to"`
	// in: query
	Limit int64 `json:"limit"`
	// in: query
	Offset int64 `json:"offset"`
}

// swagger:parameters listDeployments
//
//nolint:unused // Used by Swagger specification generation.
type listDeploymentsQueryParam struct {
	// Literal case-insensitive search of project, environment, release, or note. Maximum 1000 bytes.
	// in: query
	Q string `json:"q"`
	// in: query
	EnvID int64 `json:"env_id"`
	// in: query
	Status string `json:"status"`
	// in: query
	From int64 `json:"from"`
	// in: query
	To int64 `json:"to"`
	// in: query
	Limit int64 `json:"limit"`
	// in: query
	Offset int64 `json:"offset"`
}

// swagger:parameters streamLogs
//
//nolint:unused // Used by Swagger specification generation.
type streamLogsQueryParam struct {
	// Format is sse, ndjson, or structured (SSE with step metadata).
	//
	// in: query
	Format string `json:"format"`
	// Replay events with an ID greater than this cursor.
	//
	// in: query
	// minimum: 0
	After int64 `json:"after"`
	// Reconnection cursor; overrides after.
	//
	// in: header
	LastEventID string `json:"Last-Event-ID"`
	// Bound structured display text to 16 KiB. Defaults to false.
	// in: query
	Preview bool `json:"preview"`
}

// swagger:parameters deploymentEvents
//
//nolint:unused // Used by Swagger specification generation.
type deploymentEventsQueryParam struct {
	// Replay events with an ID greater than this cursor.
	//
	// in: query
	// minimum: 0
	After int64 `json:"after"`
	// Reconnection cursor; overrides after.
	//
	// in: header
	LastEventID string `json:"Last-Event-ID"`
}

// swagger:parameters streamRunbookLogs
//
//nolint:unused // Used by Swagger specification generation.
type streamRunbookLogsQueryParam struct {
	// Format is sse, ndjson, or structured.
	//
	// in: query
	Format string `json:"format"`
	// Replay events with an ID greater than this cursor.
	//
	// in: query
	// minimum: 0
	After int64 `json:"after"`
	// Reconnection cursor; overrides after.
	//
	// in: header
	LastEventID string `json:"Last-Event-ID"`
	// Bound structured display text to 16 KiB. Defaults to false.
	// in: query
	Preview bool `json:"preview"`
}

// swagger:parameters listRunbookExecutions
//
//nolint:unused // Used by Swagger specification generation.
type listRunbookExecutionsQueryParam struct {
	// in: query
	Limit int64 `json:"limit"`
	// in: query
	Offset int64 `json:"offset"`
}

// swagger:parameters auditLog
//
//nolint:unused // Used by Swagger specification generation.
type listAuditLogsQueryParam struct {
	// Exact current actor name or email. ASCII case is ignored.
	// in: query
	User string `json:"user"`
	// in: query
	Limit int64 `json:"limit"`
	// in: query
	UserID int64 `json:"user_id"`
	// in: query
	Action string `json:"action"`
	// in: query
	EntityType string `json:"entity_type"`
}

// swagger:parameters listAllTokens
//
//nolint:unused // Used by Swagger specification generation.
type listAllTokensQueryParam struct {
	// in: query
	UserID int64 `json:"user_id"`
	// in: query
	Limit int64 `json:"limit"`
	// in: query
	Offset int64 `json:"offset"`
}

// swagger:parameters listTokens adminListUserTokens
//
//nolint:unused // Used by Swagger specification generation.
type listTokensQueryParam struct {
	// in: query
	Limit int64 `json:"limit"`
	// in: query
	Offset int64 `json:"offset"`
}

// swagger:parameters listVariables
//
//nolint:unused // Used by Swagger specification generation.
type listVariablesQueryParam struct {
	// Set to name to sort by variable name and environment ID.
	// in: query
	// enum: name
	Sort string `json:"sort"`
	// in: query
	EnvironmentID int64 `json:"environment_id"`
	// in: query
	SecretOnly bool `json:"secret_only"`
	// in: query
	Limit int64 `json:"limit"`
	// in: query
	Offset int64 `json:"offset"`
}

// swagger:parameters listReleases
//
//nolint:unused // Used by Swagger specification generation.
type listReleasesQueryParam struct {
	// in: query
	Limit int64 `json:"limit"`
	// in: query
	Offset int64 `json:"offset"`
}

// swagger:parameters listProjects
//
//nolint:unused // Used by Swagger specification generation.
type listProjectsQueryParam struct {
	// Return projects with a newer release for at least one environment.
	// in: query
	UpdatesAvailable bool `json:"updates_available"`
	// Search project names and descriptions. Matching ignores ASCII case.
	// in: query
	Query string `json:"q"`
	// Omit for all groups. Use 0 for Ungrouped or a positive group ID.
	// in: query
	GroupID int64 `json:"group_id"`
	// Name A-Z by default. Use newest for creation time or name_desc for reverse name order.
	// in: query
	// enum: newest,name,name_desc
	// default: name
	Sort string `json:"sort"`
	// in: query
	Limit int64 `json:"limit"`
	// in: query
	Offset int64 `json:"offset"`
}

// swagger:parameters adminListUsers
//
//nolint:unused // Used by Swagger specification generation.
type listUsersQueryParam struct {
	// in: query
	Limit int64 `json:"limit"`
	// in: query
	Offset int64 `json:"offset"`
}

// swagger:parameters listEnvironments
//
//nolint:unused // Used by Swagger specification generation.
type listEnvironmentsQueryParam struct {
	// Literal case-insensitive environment name search. Maximum 1000 bytes.
	// in: query
	Q string `json:"q"`
	// in: query
	Limit int64 `json:"limit"`
	// in: query
	Offset int64 `json:"offset"`
}

// swagger:parameters listLifecycles
//
//nolint:unused // Used by Swagger specification generation.
type listLifecyclesQueryParam struct {
	// in: query
	Limit int64 `json:"limit"`
	// in: query
	Offset int64 `json:"offset"`
}

// swagger:parameters listSteps
//
//nolint:unused // Used by Swagger specification generation.
type listStepsQueryParam struct {
	// in: query
	Limit int64 `json:"limit"`
	// in: query
	Offset int64 `json:"offset"`
}

// swagger:parameters listTemplates
//
//nolint:unused // Used by Swagger specification generation.
type listTemplatesQueryParam struct {
	// in: query
	Limit int64 `json:"limit"`
	// in: query
	Offset int64 `json:"offset"`
}

// swagger:parameters listSchedules
//
//nolint:unused // Used by Swagger specification generation.
type listSchedulesQueryParam struct {
	// in: query
	Limit int64 `json:"limit"`
	// in: query
	Offset int64 `json:"offset"`
}

// swagger:parameters listMembers
//
//nolint:unused // Used by Swagger specification generation.
type listMembersQueryParam struct {
	// in: query
	Limit int64 `json:"limit"`
	// in: query
	Offset int64 `json:"offset"`
}

// swagger:parameters createRunbook saveRunbookVersion
//
//nolint:unused // Used by Swagger specification generation.
type runbookSaveBodyParam struct {
	// in: body
	// required: true
	Body swaggerRunbookSaveRequest `json:"body"`
}

// swagger:parameters executeRunbook
//
//nolint:unused // Used by Swagger specification generation.
type runbookExecuteBodyParam struct {
	// in: body
	// required: true
	Body swaggerRunbookExecuteRequest `json:"body"`
}

// swagger:parameters createRunbookSchedule
//
//nolint:unused // Used by Swagger specification generation.
type runbookScheduleBodyParam struct {
	// in: body
	// required: true
	Body swaggerRunbookScheduleRequest `json:"body"`
}

// swagger:parameters importGitRunbooks
//
//nolint:unused // Used by Swagger specification generation.
type gitRunbookApprovalBody struct {
	// in: body
	// required: true
	Body gitRunbookApproval `json:"body"`
}

// swagger:parameters exportGitSteps
//
//nolint:unused // Used by Swagger specification generation.
type exportGitStepsQueryParam struct {
	// Include managed ArgoCD targets when the project also has a ZIP package repository.
	// in: query
	IncludeArgoCD bool `json:"include_argocd"`
}

// swagger:parameters pushGitRunbooksExport
//
//nolint:unused // Used by Swagger specification generation.
type gitRunbookPushBody struct {
	// in: body
	// required: true
	Body gitExportPushRequest `json:"body"`
}
