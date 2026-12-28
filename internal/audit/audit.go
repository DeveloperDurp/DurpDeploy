package audit

import (
	"context"
	"database/sql"
	"encoding/json"
	"log/slog"
	"net/http"
	"regexp"
	"strconv"
	"strings"

	"github.com/go-chi/chi/v5"
	"github.com/go-chi/chi/v5/middleware"

	"durpdeploy/internal/auth"
	"durpdeploy/internal/db"
	"durpdeploy/internal/repository"
	"durpdeploy/internal/requestmeta"
)

// Entry is the audit record a caller wants to persist. Callers that
// cannot be reached by the middleware, or that need to record before
// mutating state, build one of these and call Record directly.
type Entry struct {
	UserID     sql.NullInt64
	Action     string
	EntityType string
	EntityID   sql.NullInt64
	Details    string // raw JSON string; empty means NULL
}

// Record inserts an audit_log row. If the insert fails, Record logs a
// warning and lets the request continue.
func Record(ctx context.Context, repo *repository.Repository, e Entry) {
	if _, err := repo.Queries.CreateAuditLog(ctx, logParams(ctx, e)); err != nil {
		slog.Warn("audit insert failed", "action", e.Action, "err", err)
	}
}

func WindowOverride(r *http.Request, status int) db.CreateAuditLogParams {
	user := auth.UserFromContext(r.Context())
	return logParams(r.Context(), Entry{
		UserID: sql.NullInt64{Int64: user.ID, Valid: true},
		Details: buildDetails(
			r,
			requestOutcome{action: "deployment_window_run_now", status: status},
		),
	})
}

func logParams(ctx context.Context, e Entry) db.CreateAuditLogParams {
	if token := auth.TokenFromContext(ctx); token != nil {
		details := map[string]any{}
		if e.Details != "" {
			_ = json.Unmarshal([]byte(e.Details), &details)
		}
		if details == nil {
			details = map[string]any{}
		}
		details["api_token_id"] = token.ID
		if token.ProjectID != 0 {
			details["project_id"] = token.ProjectID
		}
		encoded, err := json.Marshal(details)
		if err == nil {
			e.Details = string(encoded)
		}
	}
	var details sql.NullString
	if e.Details != "" {
		details = sql.NullString{String: e.Details, Valid: true}
	}
	return db.CreateAuditLogParams{
		UserID:     e.UserID,
		Action:     e.Action,
		EntityType: e.EntityType,
		EntityID:   e.EntityID,
		Details:    details,
	}
}

// entityIDRe captures the first numeric path segment, e.g. /projects/42
// → 42. Used to populate entity_id when the route references one.
var entityIDRe = regexp.MustCompile(`^/\w+/(\d+)`)

// methodVerb maps an HTTP method to the action verb used by the
// fallback heuristic when a route is not in actionMap.
var methodVerb = map[string]string{
	http.MethodPost:   "create",
	http.MethodPut:    "update",
	http.MethodPatch:  "update",
	http.MethodDelete: "delete",
}

// Middleware wraps a protected route group and records an audit_log
// entry for every successful state-changing request (POST/PUT/PATCH/
// DELETE returning 2xx/3xx). It must run AFTER auth.AuthMiddleware
// (so the user is in context) and AFTER auth.CSRFMiddleware (so CSRF
// rejections don't generate audit entries).
//
// ponytail: central middleware over per-handler inserts. Handlers that
// record directly suppress the middleware entry. Ceiling: action
// inference is lossy for routes outside actionMap — the fallback
// heuristic names them verb_<singularized first segment>. Add a map
// entry when you need the exact name.
func Middleware(repo *repository.Repository) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			state := &requestState{}
			r = r.WithContext(
				context.WithValue(r.Context(), requestStateKey{}, state),
			)
			ww := middleware.NewWrapResponseWriter(w, r.ProtoMajor)
			next.ServeHTTP(ww, r)

			if state.suppress {
				return
			}
			if !isStateChanging(r.Method) {
				return
			}
			// A rollout control can commit before the response reload loses access.
			if !successStatus(ww.Status()) && state.rolloutID == 0 {
				return
			}

			recordSuccessfulWrite(r, repo, state, ww.Status())
		})
	}
}

func recordSuccessfulWrite(
	r *http.Request,
	repo *repository.Repository,
	state *requestState,
	status int,
) {
	action, entityType := deriveAction(r)
	if action == "" {
		return
	}
	switch action {
	case "deployment_window_run_now":
		return // The override and its audit record commit together.
	case "set_environment_windows",
		"set_project_windows", "delete_environment_windows", "delete_project_windows":
		if !state.windowChanged {
			return
		}
	}
	if isArgoConfigSave(r) && !state.argoConfigSaved {
		return
	}
	if action == "update_metrics_settings" && !state.metricsSettingsSaved {
		return
	}
	if action == "apply_library_template" &&
		state.libraryTemplate == nil {
		// Project permission toasts return 200 without applying a template.
		return
	}
	if action == "retry_deployment_step" &&
		state.stepRetry == nil {
		// Project permission toasts return 200 without creating a step retry.
		return
	}
	// HTMX permission denials return 200 without a mutation.
	if entityType == "project_group" &&
		state.projectGroupChange == nil {
		return
	}
	if isAccessGroupEntityType(entityType) &&
		state.accessGroupChange == nil {
		return
	}
	if (action == "update_credential_metadata" || action == "rotate_credential" || action == "create_credential" || action == "enroll_credential" || action == "delete_credential") &&
		state.overridden == nil {
		return
	}

	var userID sql.NullInt64
	if u := auth.UserFromContext(r.Context()); u != nil {
		userID = sql.NullInt64{Int64: u.ID, Valid: true}
	}

	var entityID sql.NullInt64
	routeID := chi.URLParam(r, "id")
	if action == "delete_release" {
		routeID = chi.URLParam(r, "releaseId")
		if routeID == "" {
			routeID = chi.URLParam(r, "relId")
		}
	}
	if entityType == "release_rollout" {
		// Only committed actions set the target. A permission toast also returns 200.
		if state.rolloutID == 0 {
			return
		}
		entityID = sql.NullInt64{Int64: state.rolloutID, Valid: true}
	} else if routeID != "" {
		if v, err := strconv.ParseInt(routeID, 10, 64); err == nil {
			entityID = sql.NullInt64{Int64: v, Valid: true}
		}
	} else if m := entityIDRe.FindStringSubmatch(r.URL.Path); m != nil {
		if v, err := strconv.ParseInt(m[1], 10, 64); err == nil {
			entityID = sql.NullInt64{Int64: v, Valid: true}
		}
	}
	reason := ""
	if state.overridden != nil {
		action = state.overridden.action
		entityType = state.overridden.entityType
		entityID = state.overridden.entityID
		reason = state.overridden.reason
	}

	Record(r.Context(), repo, Entry{
		UserID:     userID,
		Action:     action,
		EntityType: entityType,
		EntityID:   entityID,
		Details: buildDetails(r, requestOutcome{
			status: status, action: action, reason: reason,
		}),
	})
}

func isAccessGroupEntityType(entityType string) bool {
	switch entityType {
	case "access_group",
		"access_group_member",
		"oidc_group_mapping",
		"project_access_group":
		return true
	default:
		return false
	}
}

func isStateChanging(method string) bool {
	switch method {
	case http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete:
		return true
	}
	return false
}

func isArgoConfigSave(r *http.Request) bool {
	if r.Method != http.MethodPost {
		return false
	}
	projectPath, ok := strings.CutPrefix(r.URL.Path, "/projects/")
	_, targetPath, _ := strings.Cut(projectPath, "/")
	return ok && (targetPath == "argocd/application" ||
		targetPath == "argocd/connection")
}

func successStatus(status int) bool {
	return status >= 200 && status < 400
}

// deriveAction returns (action, entity_type). It first tries the
// explicit actionMap keyed by "METHOD <chi RoutePattern>". If the
// pattern is empty or absent, it falls back to a method+segment
// heuristic.
func deriveAction(r *http.Request) (string, string) {
	pattern := chi.RouteContext(r.Context()).RoutePattern()
	if pattern != "" {
		if action, ok := actionMap[r.Method+" "+pattern]; ok {
			return action, entityTypeFromAction(action)
		}
	}
	return fallbackAction(r)
}

// entityTypeFromAction splits "create_project" → "project", "login" →
// "user". Single-word actions (login, logout) are user-scoped.
func entityTypeFromAction(action string) string {
	if idx := strings.Index(action, "_"); idx != -1 {
		return action[idx+1:]
	}
	return "user"
}

// fallbackAction derives a lossy action from method + first path
// segment: POST /projects/... → "create_project". The entity_type is
// the singular form of the first segment.
func fallbackAction(r *http.Request) (string, string) {
	verb, ok := methodVerb[r.Method]
	if !ok {
		return "", ""
	}
	seg := firstPathSegment(r.URL.Path)
	if seg == "" {
		return "", ""
	}
	entity := singularize(seg)
	return verb + "_" + entity, entity
}

func firstPathSegment(path string) string {
	s := strings.Trim(path, "/")
	if s == "" {
		return ""
	}
	if idx := strings.Index(s, "/"); idx != -1 {
		s = s[:idx]
	}
	return s
}

// singularize strips a trailing 's' from the segment. Good enough for
// the registered routes (projects, environments, deployments,
// lifecycles, templates). "variables" → "variable", "steps" → "step".
//
// ponytail: naive plural strip. Replace with a proper inflector if
// routes ever use irregular plurals.
func singularize(seg string) string {
	if strings.HasSuffix(seg, "s") && len(seg) > 1 {
		return seg[:len(seg)-1]
	}
	return seg
}

// buildDetails marshals a small JSON object with request metadata plus
// the entity "name" form field when present. The middleware runs after
// the handler, so r.Form is already populated and r.FormValue("name")
// returns the parsed value.
//
// ponytail: log only the "name" field, never the full form. "name" is
// the human label for projects/environments/lifecycles/templates/steps
// — never secret. /login (email/password) is outside the middleware
// group, and variables use "key"/"value" (not "name"), so secret
// variable values and passwords are never logged here. If a future
// route puts a secret in a field literally named "name", gate it in
// actionMap instead.
func buildDetails(r *http.Request, outcome requestOutcome) string {
	ip := requestmeta.ClientIP(r)
	details := map[string]any{
		"ip":         ip,
		"user_agent": r.UserAgent(),
		"status":     outcome.status,
		"method":     r.Method,
		"path":       r.URL.Path,
	}
	if name := r.FormValue("name"); name != "" {
		details["name"] = name
	}
	addRunbookDeletionDetails(r, details)
	if strings.Contains(outcome.action, "agent") {
		details["agent_id"] = chi.URLParam(r, "id")
	}
	addRequestStateDetails(r, outcome.action, details)
	if outcome.action == "mfa_admin_reset" {
		reason := outcome.reason
		if reason == "" {
			reason = r.PostFormValue("reason")
		}
		details["reason"] = reason
	}
	b, err := json.Marshal(details)
	if err != nil {
		return ""
	}
	return string(b)
}

func addRequestStateDetails(
	r *http.Request,
	action string,
	details map[string]any,
) {
	state, ok := r.Context().Value(requestStateKey{}).(*requestState)
	if !ok {
		return
	}
	if state.projectGroupChange != nil {
		details["project_group_change"] = state.projectGroupChange
	}
	if state.accessGroupChange != nil {
		details["access_group_change"] = state.accessGroupChange
	}
	if state.lifecycleStagePolicy != nil {
		details["lifecycle_stage"] = state.lifecycleStagePolicy
	}
	if state.projectAutoDeploy != nil {
		details["project_auto_deploy"] = state.projectAutoDeploy
	}
	if state.stepRetry != nil {
		details["step_retry"] = state.stepRetry
	}
	if state.argoGrantID != "" {
		details["grant_id"] = state.argoGrantID
		details["environment_id"] = state.argoEnvironmentID
	}
	if state.libraryTemplate != nil {
		details["library_template"] = state.libraryTemplate
	}
	if state.releaseSource != nil {
		details["release_id"] = state.releaseID
		details["provenance"] = state.releaseSource
	}
	if state.stepSelection != nil {
		details["step_selection"] = state.stepSelection
	}
	if state.gitImportSHA != "" {
		details["git_imported"] = true
		details["git_imported_sha"] = state.gitImportSHA
		details["git_confirmed_replacement"] = state.gitImportConfirmed
	}
	if state.tokenID != "" {
		details["token_id"] = state.tokenID
		details["scope"] = state.tokenScope.Scope
		details["token_role"] = state.tokenScope.Role
		details["project_ids"] = state.tokenScope.ProjectIDs
		if state.tokenScope.ExpiresAt != nil {
			details["expires_at"] = *state.tokenScope.ExpiresAt
		}
		if state.tokenScope.Execute != nil {
			details["execute"] = state.tokenScope.Execute
		}
		if state.previousTokenScope != nil {
			details["previous_scope"] = state.previousTokenScope
		}
	}
	if state.executionDetails != nil {
		for k, v := range state.executionDetails {
			details[k] = v
		}
	}
	if strings.Contains(action, "agent") {
		if state.agentLabel != "" {
			details["label"] = state.agentLabel
		}
		if state.agentEnvironmentID != 0 {
			details["environment_id"] = state.agentEnvironmentID
		}
	}
	if state.agentActor != "" {
		details["agent_id"] = state.agentActor
	}
	if state.rolloutProjectID > 0 {
		details["project_id"] = state.rolloutProjectID
	}
	if state.targetUserID > 0 {
		details["target_user_id"] = state.targetUserID
	}
}
