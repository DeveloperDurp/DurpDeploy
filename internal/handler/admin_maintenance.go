package handler

import (
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"

	"durpdeploy/internal/audit"
	"durpdeploy/internal/auth"
	"durpdeploy/internal/db"
	"durpdeploy/internal/repository"
	"durpdeploy/internal/requestmeta"
	"durpdeploy/views/pages"
	"github.com/go-chi/chi/v5"
)

func (h *AdminHandler) QueueMaintenance(
	w http.ResponseWriter,
	r *http.Request,
) {
	notice := maintenanceStatusNotice(r.URL.Query().Get("status"))
	h.renderQueueMaintenance(w, r, http.StatusOK, notice, "")
}

func (h *AdminHandler) ReconcileDeploymentQueue(
	w http.ResponseWriter,
	r *http.Request,
) {
	id, user, encoded, ok := h.parseQueueMaintenanceForm(w, r)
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
		h.renderQueueMaintenance(
			w,
			r,
			http.StatusNotFound,
			"",
			"Deployment not found.",
		)
	case errors.Is(err, repository.ErrQueueRecoveryBlocked):
		h.renderQueueMaintenance(
			w,
			r,
			http.StatusConflict,
			"",
			err.Error(),
		)
	case err != nil:
		http.Error(
			w,
			"Could not reconcile deployment queue",
			http.StatusInternalServerError,
		)
	default:
		audit.Suppress(r)
		if changed {
			http.Redirect(
				w,
				r,
				"/admin/maintenance?status=reconciled",
				http.StatusSeeOther,
			)
			return
		}
		http.Redirect(
			w,
			r,
			"/admin/maintenance?status=unchanged",
			http.StatusSeeOther,
		)
	}
}

func (h *AdminHandler) ResolveDeploymentQueue(
	w http.ResponseWriter,
	r *http.Request,
) {
	id, user, encoded, ok := h.parseQueueMaintenanceForm(w, r)
	if !ok {
		return
	}
	ack := parseCheckboxValue(r.FormValue("acknowledge_unconfirmed_cleanup"))
	if !ack {
		h.renderQueueMaintenance(
			w,
			r,
			http.StatusUnprocessableEntity,
			"",
			"You must acknowledge unconfirmed remote cleanup before resolving an orphaned slot.",
		)
		return
	}
	reason, err := repository.NormalizeQueueResolveReason(
		r.FormValue("reason"),
	)
	if err != nil {
		h.renderQueueMaintenance(
			w,
			r,
			http.StatusUnprocessableEntity,
			"",
			err.Error(),
		)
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
		h.renderQueueMaintenance(
			w,
			r,
			http.StatusNotFound,
			"",
			"Deployment not found.",
		)
	case errors.Is(err, repository.ErrQueueResolveInvalidReason):
		h.renderQueueMaintenance(
			w,
			r,
			http.StatusUnprocessableEntity,
			"",
			err.Error(),
		)
	case errors.Is(err, repository.ErrQueueRecoveryBlocked):
		h.renderQueueMaintenance(
			w,
			r,
			http.StatusConflict,
			"",
			err.Error(),
		)
	case err != nil:
		http.Error(
			w,
			"Could not resolve deployment queue slot",
			http.StatusInternalServerError,
		)
	default:
		audit.Suppress(r)
		if result.Changed {
			http.Redirect(
				w,
				r,
				"/admin/maintenance?status=resolved",
				http.StatusSeeOther,
			)
			return
		}
		http.Redirect(
			w,
			r,
			"/admin/maintenance?status=unchanged",
			http.StatusSeeOther,
		)
	}
}

func (h *AdminHandler) parseQueueMaintenanceForm(
	w http.ResponseWriter,
	r *http.Request,
) (int64, *db.User, []byte, bool) {
	id, err := strconv.ParseInt(chi.URLParam(r, "id"), 10, 64)
	if err != nil || id <= 0 {
		h.renderQueueMaintenance(
			w,
			r,
			http.StatusBadRequest,
			"",
			"Invalid deployment ID.",
		)
		return 0, nil, nil, false
	}
	user := auth.UserFromContext(r.Context())
	if user == nil || user.Role != "admin" {
		http.Error(w, "Administrator required", http.StatusForbidden)
		return 0, nil, nil, false
	}
	encoded, err := json.Marshal(map[string]any{
		"ip":     requestmeta.ClientIP(r),
		"method": r.Method,
		"path":   r.URL.Path,
		"source": "web",
	})
	if err != nil {
		http.Error(
			w,
			"Could not encode audit details",
			http.StatusInternalServerError,
		)
		return 0, nil, nil, false
	}
	return id, user, encoded, true
}

func (h *AdminHandler) renderQueueMaintenance(
	w http.ResponseWriter,
	r *http.Request,
	statusCode int,
	notice, errMsg string,
) {
	slots, err := h.repo.DeploymentQueueDiagnostics(r.Context())
	if err != nil {
		http.Error(
			w,
			"Could not diagnose deployment queues",
			http.StatusInternalServerError,
		)
		return
	}
	orphaned, err := h.repo.OrphanedRemoteDeployments(r.Context())
	if err != nil {
		http.Error(
			w,
			"Could not diagnose orphaned remote deployments",
			http.StatusInternalServerError,
		)
		return
	}
	if statusCode != http.StatusOK {
		w.WriteHeader(statusCode)
	}
	if err := pages.AdminMaintenancePage(
		slots,
		orphaned,
		notice,
		errMsg,
		"/admin/maintenance",
	).Render(r.Context(), w); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
	}
}

func maintenanceStatusNotice(status string) string {
	switch status {
	case "reconciled":
		return "Released the queue slot using recorded cleanup confirmation."
	case "resolved":
		return "Recorded operator override for orphaned remote work and updated queue state."
	case "unchanged":
		return "No queue slot change was needed."
	default:
		return ""
	}
}

func parseCheckboxValue(raw string) bool {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "1", "true", "on", "yes":
		return true
	default:
		return false
	}
}
