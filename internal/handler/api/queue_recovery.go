package api

import (
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"

	"durpdeploy/internal/audit"
	"durpdeploy/internal/auth"
	"durpdeploy/internal/db"
	"durpdeploy/internal/repository"
	"durpdeploy/internal/requestmeta"
	"github.com/go-chi/chi/v5"
)

// QueueMaintenanceResponse reports current queue owners and persisted blockers.
// swagger:model QueueMaintenanceResponse
type QueueMaintenanceResponse struct {
	Status              string                     `json:"status"`
	Slots               []repository.QueueRecovery `json:"slots"`
	OrphanedDeployments []repository.QueueRecovery `json:"orphaned_deployments"`
}

// QueueReconciliationResponse reports whether this request released the slot.
// swagger:model QueueReconciliationResponse
type QueueReconciliationResponse struct {
	DeploymentID int64 `json:"deployment_id"`
	Changed      bool  `json:"changed"`
}

// ResolveQueueRequest attests operator responsibility for unconfirmed cleanup
// on revoked or missing remote agents.
// swagger:model ResolveQueueRequest
type ResolveQueueRequest struct {
	// Explicit confirmation accepting unconfirmed remote cleanup.
	// required: true
	AcknowledgeUnconfirmedCleanup bool `json:"acknowledge_unconfirmed_cleanup"`
	// Operator-supplied audit reason (1 to 500 bytes, no control characters).
	// required: true
	Reason string `json:"reason"`
}

// QueueResolutionResponse reports the result of an operator-attested override.
// swagger:model QueueResolutionResponse
type QueueResolutionResponse struct {
	DeploymentID       int64    `json:"deployment_id"`
	Changed            bool     `json:"changed"`
	SlotReleased       bool     `json:"slot_released"`
	OverriddenRuns     int64    `json:"overridden_remote_runs"`
	OverriddenAgentIDs []string `json:"overridden_agent_ids,omitempty"`
}

// swagger:parameters reconcileDeploymentQueue
//
//nolint:unused // Used by Swagger specification generation.
type reconcileDeploymentQueueParam struct {
	// in: path
	// required: true
	ID int64 `json:"id"`
}

// swagger:parameters resolveDeploymentQueue
//
//nolint:unused // Used by Swagger specification generation.
type resolveDeploymentQueueParam struct {
	// in: path
	// required: true
	ID int64 `json:"id"`
	// in: body
	// required: true
	Body ResolveQueueRequest
}

// swagger:route POST /admin/maintenance/deployments/{id}/reconcile admin reconcileDeploymentQueue
//
// Reconcile one queue slot using existing cleanup evidence.
//
// Security:
//
//	bearer:
//
// Responses:
//
//	200: body:QueueReconciliationResponse
//	400: body:BadRequestError
//	401: body:UnauthorizedError
//	403: body:ForbiddenError
//	404: body:NotFoundError
//	409: body:ConflictError
//	413: body:RequestEntityTooLargeError
//	500: body:ServerError
func (h *AdminHandler) ReconcileDeploymentQueue(
	w http.ResponseWriter,
	r *http.Request,
) {
	id, user, encoded, ok := parseQueueAdminRequest(w, r)
	if !ok {
		return
	}
	changed, err := h.repo.ReconcileDeploymentQueue(
		r.Context(),
		id,
		db.CreateAuditLogParams{
			UserID:  sql.NullInt64{Int64: user.ID, Valid: true},
			Details: sql.NullString{String: string(encoded), Valid: true},
		},
	)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		RespondError(w, http.StatusNotFound, "Deployment not found")
	case errors.Is(err, repository.ErrQueueRecoveryBlocked):
		RespondError(w, http.StatusConflict, err.Error())
	case err != nil:
		RespondError(
			w,
			http.StatusInternalServerError,
			"Could not reconcile deployment queue",
		)
	default:
		// The required actor event commits with the queue mutation.
		audit.Suppress(r)
		RespondJSON(
			w,
			http.StatusOK,
			QueueReconciliationResponse{DeploymentID: id, Changed: changed},
		)
	}
}

// swagger:route POST /admin/maintenance/deployments/{id}/resolve admin resolveDeploymentQueue
//
// Resolve orphaned remote work for revoked or missing agents with explicit
// administrator attestation, without fabricating cleanup_confirmed_at.
//
// Consumes:
//   - application/json
//
// Produces:
//   - application/json
//
// Security:
//
//	bearer:
//
// Responses:
//
//	200: body:QueueResolutionResponse
//	400: body:BadRequestError
//	401: body:UnauthorizedError
//	403: body:ForbiddenError
//	404: body:NotFoundError
//	409: body:ConflictError
//	413: body:RequestEntityTooLargeError
//	415: body:BadRequestError
//	422: body:ValidationError
//	500: body:ServerError
func (h *AdminHandler) ResolveDeploymentQueue(
	w http.ResponseWriter,
	r *http.Request,
) {
	id, user, encoded, ok := parseQueueAdminRequest(w, r)
	if !ok {
		return
	}
	var req ResolveQueueRequest
	if !readJSONBool(w, r, &req) {
		return
	}
	if !req.AcknowledgeUnconfirmedCleanup {
		RespondError(
			w,
			http.StatusUnprocessableEntity,
			"acknowledge_unconfirmed_cleanup must be true",
		)
		return
	}
	reason, err := repository.NormalizeQueueResolveReason(req.Reason)
	if err != nil {
		RespondError(w, http.StatusUnprocessableEntity, err.Error())
		return
	}
	result, err := h.repo.ResolveOrphanedDeploymentQueue(
		r.Context(),
		id,
		reason,
		db.CreateAuditLogParams{
			UserID:  sql.NullInt64{Int64: user.ID, Valid: true},
			Details: sql.NullString{String: string(encoded), Valid: true},
		},
	)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		RespondError(w, http.StatusNotFound, "Deployment not found")
	case errors.Is(err, repository.ErrQueueResolveInvalidReason):
		RespondError(w, http.StatusUnprocessableEntity, err.Error())
	case errors.Is(err, repository.ErrQueueRecoveryBlocked):
		RespondError(w, http.StatusConflict, err.Error())
	case err != nil:
		RespondError(
			w,
			http.StatusInternalServerError,
			"Could not resolve deployment queue slot",
		)
	default:
		// The required actor event commits with the queue mutation.
		audit.Suppress(r)
		RespondJSON(w, http.StatusOK, QueueResolutionResponse{
			DeploymentID:       result.DeploymentID,
			Changed:            result.Changed,
			SlotReleased:       result.SlotReleased,
			OverriddenRuns:     result.OverriddenRuns,
			OverriddenAgentIDs: result.OverriddenAgentIDs,
		})
	}
}

func parseQueueAdminRequest(
	w http.ResponseWriter,
	r *http.Request,
) (int64, *db.User, []byte, bool) {
	id, err := strconv.ParseInt(chi.URLParam(r, "id"), 10, 64)
	if err != nil || id <= 0 {
		RespondError(w, http.StatusBadRequest, "Invalid deployment ID")
		return 0, nil, nil, false
	}
	user := auth.UserFromContext(r.Context())
	if user == nil || user.Role != "admin" {
		RespondError(w, http.StatusForbidden, "Administrator required")
		return 0, nil, nil, false
	}
	details := map[string]any{
		"ip":     requestmeta.ClientIP(r),
		"method": r.Method,
		"path":   r.URL.Path,
	}
	if token := auth.TokenFromContext(r.Context()); token != nil {
		details["api_token_id"] = token.ID
	}
	encoded, err := json.Marshal(details)
	if err != nil {
		RespondError(
			w,
			http.StatusInternalServerError,
			"Could not encode audit details",
		)
		return 0, nil, nil, false
	}
	return id, user, encoded, true
}
