package handler

import (
	"database/sql"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"

	"github.com/go-chi/chi/v5"

	"durpdeploy/internal/audit"
	"durpdeploy/internal/auth"
	"durpdeploy/internal/db"
	"durpdeploy/internal/repository"
	"durpdeploy/views/pages"
)

const (
	lifecyclesPath            = "/lifecycles"
	lifecyclesContentTarget   = "#lifecycles-content"
	invalidLifecycleIDMessage = "Invalid lifecycle ID"
	lifecycleNameEmpty        = "Name is required"
	lifecycleNameConflict     = "A lifecycle with this name already exists"
)

type LifecycleHandler struct {
	repo *repository.Repository
}

func NewLifecycleHandler(repo *repository.Repository) *LifecycleHandler {
	return &LifecycleHandler{repo: repo}
}

func (h *LifecycleHandler) ListLifecycles(
	w http.ResponseWriter,
	r *http.Request,
) {
	lifecycles, err := h.repo.Queries.ListLifecyclesWithStageCounts(r.Context())
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}

	rows := make([]pages.LifecycleRow, len(lifecycles))
	for i, lc := range lifecycles {
		rows[i] = pages.LifecycleRow{
			Lifecycle: db.Lifecycle{
				ID: lc.ID, Name: lc.Name,
				Description: lc.Description, CreatedAt: lc.CreatedAt,
			},
			StageCount: lc.StageCount,
		}
	}

	if err := pages.LifecyclesListPage(rows, r.URL.Path).
		Render(r.Context(), w); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
	}
}

func (h *LifecycleHandler) NewLifecycle(
	w http.ResponseWriter,
	r *http.Request,
) {
	if err := pages.LifecycleFormPage(db.Lifecycle{}, false, "", r.URL.Path).
		Render(r.Context(), w); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
	}
}

func (h *LifecycleHandler) CreateLifecycle(
	w http.ResponseWriter,
	r *http.Request,
) {
	if err := r.ParseForm(); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}

	name := strings.TrimSpace(r.FormValue("name"))
	if name == "" {
		lc := db.Lifecycle{
			Name: name,
			Description: sql.NullString{
				String: r.FormValue("description"),
				Valid:  r.FormValue("description") != "",
			},
		}
		WriteFormError(
			w,
			r,
			pages.LifecycleForm(lc, false, lifecycleNameEmpty),
			pages.LifecycleFormPage(lc, false, lifecycleNameEmpty, r.URL.Path),
		)
		return
	}

	desc := r.FormValue("description")
	_, err := h.repo.Queries.CreateLifecycle(
		r.Context(),
		db.CreateLifecycleParams{
			Name:        name,
			Description: sql.NullString{String: desc, Valid: desc != ""},
		},
	)
	if err != nil {
		if IsUniqueViolation(err) {
			lc := db.Lifecycle{
				Name: name,
				Description: sql.NullString{
					String: r.FormValue("description"),
					Valid:  r.FormValue("description") != "",
				},
			}
			WriteFormError(
				w,
				r,
				pages.LifecycleForm(
					lc,
					false,
					lifecycleNameConflict,
				),
				pages.LifecycleFormPage(
					lc,
					false,
					lifecycleNameConflict,
					r.URL.Path,
				),
			)
			return
		}
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}

	if retargetFormDialog(w, r, lifecyclesContentTarget) {
		h.ListLifecycles(w, r)
		return
	}

	if r.Header.Get(hxRequestHeader) == "true" {
		w.Header().Set("HX-Redirect", "/lifecycles")
		return
	}
	http.Redirect(w, r, lifecyclesPath, http.StatusSeeOther)
}

func (h *LifecycleHandler) EditLifecycle(
	w http.ResponseWriter,
	r *http.Request,
) {
	id, err := parseLifecycleID(r)
	if err != nil {
		http.Error(w, invalidLifecycleIDMessage, http.StatusBadRequest)
		return
	}

	http.Redirect(
		w,
		r,
		lifecyclesPath+"/"+strconv.FormatInt(id, 10),
		http.StatusSeeOther,
	)
}

// SaveLifecycle handles POST /lifecycles/{id} and dispatches to update or delete
// based on the _method form field. HTML forms cannot send PUT/DELETE natively, so
// we use POST with a hidden _method override. The dispatch is per-request, so
// the route stays a single POST.
func (h *LifecycleHandler) SaveLifecycle(
	w http.ResponseWriter,
	r *http.Request,
) {
	id, err := parseLifecycleID(r)
	if err != nil {
		http.Error(w, invalidLifecycleIDMessage, http.StatusBadRequest)
		return
	}

	if err := r.ParseForm(); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}

	switch r.FormValue("_method") {
	case "delete":
		h.deleteLifecycle(w, r, id)
	case "put":
		name := strings.TrimSpace(r.FormValue("name"))
		desc := r.FormValue("description")
		if name == "" {
			lc := db.Lifecycle{
				ID:          id,
				Name:        name,
				Description: sql.NullString{String: desc, Valid: desc != ""},
			}
			if err := h.writeLifecycleDetailError(
				w, r, lc, lifecycleNameEmpty,
			); err != nil {
				http.Error(w, err.Error(), http.StatusInternalServerError)
			}
			return
		}
		_, err := h.repo.Queries.UpdateLifecycle(
			r.Context(),
			db.UpdateLifecycleParams{
				ID:          id,
				Name:        name,
				Description: sql.NullString{String: desc, Valid: desc != ""},
			},
		)
		if err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				http.NotFound(w, r)
				return
			}
			if IsUniqueViolation(err) {
				lc := db.Lifecycle{
					ID:   id,
					Name: name,
					Description: sql.NullString{
						String: desc,
						Valid:  desc != "",
					},
				}
				if err := h.writeLifecycleDetailError(
					w,
					r,
					lc,
					lifecycleNameConflict,
				); err != nil {
					http.Error(w, err.Error(), http.StatusInternalServerError)
				}
				return
			}
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		if retargetFormDialog(w, r, lifecyclesContentTarget) {
			h.ListLifecycles(w, r)
			return
		}
		if r.Header.Get(hxRequestHeader) == "true" {
			w.Header().Set("HX-Redirect", lifecyclesPath)
			return
		}
		http.Redirect(w, r, lifecyclesPath, http.StatusSeeOther)
	default:
		http.Error(w, "Unknown method", http.StatusBadRequest)
	}
}

func (h *LifecycleHandler) deleteLifecycle(
	w http.ResponseWriter,
	r *http.Request,
	id int64,
) {
	if user := auth.UserFromContext(r.Context()); user == nil ||
		user.Role != "admin" {
		http.Error(
			w,
			"Only a global admin can delete a lifecycle",
			http.StatusForbidden,
		)
		return
	}
	if err := h.repo.DeleteLifecycle(r.Context(), id); err != nil {
		if errors.Is(err, repository.ErrLifecycleInUse) {
			http.Error(w, err.Error(), http.StatusConflict)
			return
		}
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	if retargetFormDialog(w, r, lifecyclesContentTarget) {
		h.ListLifecycles(w, r)
		return
	}
	http.Redirect(w, r, lifecyclesPath, http.StatusSeeOther)
}

func (h *LifecycleHandler) AddStage(w http.ResponseWriter, r *http.Request) {
	id, err := parseLifecycleID(r)
	if err != nil {
		http.Error(w, invalidLifecycleIDMessage, http.StatusBadRequest)
		return
	}

	if err := r.ParseForm(); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}

	envID, err := strconv.ParseInt(r.FormValue("environment_id"), 10, 64)
	if err != nil {
		http.Error(w, "Invalid environment ID", http.StatusBadRequest)
		return
	}

	stage, err := h.repo.CreateLifecycleStage(
		r.Context(),
		db.CreateLifecycleStageParams{
			LifecycleID:   id,
			EnvironmentID: envID,
		},
	)
	if err != nil {
		switch {
		case errors.Is(err, repository.ErrLifecycleAutoDeployStageNotFirst):
			http.Error(w, err.Error(), http.StatusUnprocessableEntity)
		case errors.Is(err, repository.ErrLifecycleEnvironmentExists),
			errors.Is(err, repository.ErrLifecycleSortOrderConflict),
			IsUniqueViolation(err):
			http.Error(
				w,
				"environment_id or sort_order is already in this lifecycle",
				http.StatusBadRequest,
			)
		case errors.Is(err, sql.ErrNoRows):
			http.Error(w, "Lifecycle not found", http.StatusNotFound)
		default:
			http.Error(w, err.Error(), http.StatusInternalServerError)
		}
		return
	}
	audit.SetLifecycleStagePolicy(r, stage)

	http.Redirect(
		w,
		r,
		lifecyclesPath+"/"+strconv.FormatInt(id, 10),
		http.StatusSeeOther,
	)
}

func (h *LifecycleHandler) DeleteStage(w http.ResponseWriter, r *http.Request) {
	id, err := parseLifecycleID(r)
	if err != nil {
		http.Error(w, invalidLifecycleIDMessage, http.StatusBadRequest)
		return
	}

	stageID, err := strconv.ParseInt(chi.URLParam(r, "stageId"), 10, 64)
	if err != nil {
		http.Error(w, "Invalid stage ID", http.StatusBadRequest)
		return
	}

	if err := h.repo.DeleteLifecycleStage(
		r.Context(),
		id,
		stageID,
	); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			http.Error(w, "Stage not found", http.StatusNotFound)
			return
		}
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}

	http.Redirect(
		w,
		r,
		lifecyclesPath+"/"+strconv.FormatInt(id, 10),
		http.StatusSeeOther,
	)
}

func (h *LifecycleHandler) ReorderStage(
	w http.ResponseWriter,
	r *http.Request,
) {
	id, err := parseLifecycleID(r)
	if err != nil {
		http.Error(w, invalidLifecycleIDMessage, http.StatusBadRequest)
		return
	}

	if err := r.ParseForm(); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}

	stageID, err := strconv.ParseInt(r.FormValue("stage_id"), 10, 64)
	if err != nil {
		http.Error(w, "Invalid stage ID", http.StatusBadRequest)
		return
	}
	direction := r.FormValue("direction")
	if direction != "up" && direction != "down" {
		http.Error(w, "Invalid direction", http.StatusBadRequest)
		return
	}

	if err := h.repo.MoveLifecycleStage(
		r.Context(), id, stageID, direction == "up",
	); err != nil {
		switch {
		case errors.Is(err, sql.ErrNoRows):
			http.Error(w, "Stage not found", http.StatusNotFound)
		case errors.Is(err, repository.ErrLifecycleAutoDeployStageNotFirst):
			if r.Header.Get(hxRequestHeader) == "true" {
				SetToastHeader(w, "error", err.Error())
				w.Header().Set("HX-Reswap", "none")
			}
			http.Error(w, err.Error(), http.StatusUnprocessableEntity)
		default:
			http.Error(w, err.Error(), http.StatusInternalServerError)
		}
		return
	}

	http.Redirect(
		w,
		r,
		lifecyclesPath+"/"+strconv.FormatInt(id, 10),
		http.StatusSeeOther,
	)
}

func (h *LifecycleHandler) UpdateLifecycleStage(
	w http.ResponseWriter, r *http.Request,
) {
	lifecycleID, err := parseLifecycleID(r)
	if err != nil {
		http.Error(w, invalidLifecycleIDMessage, http.StatusBadRequest)
		return
	}
	idStr := chi.URLParam(r, "stageId")
	id, err := strconv.ParseInt(idStr, 10, 64)
	if err != nil {
		http.Error(w, "invalid id", http.StatusBadRequest)
		return
	}
	if err := r.ParseForm(); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	var update repository.LifecycleStageUpdate
	if r.Form.Has("requires_approval") {
		v := boolToInt64(isTruthy(r.FormValue("requires_approval")))
		update.RequiresApproval = &v
	}
	if r.Form.Has("auto_deploy") {
		v := boolToInt64(isTruthy(r.FormValue("auto_deploy")))
		update.AutoDeploy = &v
	}

	stage, err := h.repo.UpdateLifecycleStage(
		r.Context(), lifecycleID, id, update,
	)
	if err != nil {
		switch {
		case errors.Is(err, sql.ErrNoRows):
			http.Error(w, "Stage not found", http.StatusNotFound)
		case errors.Is(err, repository.ErrLifecycleAutoDeployStageNotFirst):
			if r.Header.Get(hxRequestHeader) == "true" {
				SetToastHeader(w, "error", err.Error())
				w.Header().Set("HX-Reswap", "none")
			}
			http.Error(w, err.Error(), http.StatusUnprocessableEntity)
		default:
			http.Error(w, err.Error(), http.StatusInternalServerError)
		}
		return
	}
	audit.SetLifecycleStagePolicy(r, stage)

	if r.Header.Get(hxRequestHeader) != "true" {
		http.Redirect(
			w, r,
			fmt.Sprintf("/lifecycles/%d", stage.LifecycleID),
			http.StatusSeeOther,
		)
		return
	}
	lc, err := h.repo.Queries.GetLifecycle(r.Context(), stage.LifecycleID)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	stages, err := h.repo.Queries.ListLifecycleStages(
		r.Context(), lc.ID,
	)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	idx := 0
	for i, s := range stages {
		if s.ID == id {
			idx = i
			break
		}
	}
	env, err := h.repo.Queries.GetEnvironment(
		r.Context(),
		stage.EnvironmentID,
	)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	if r.Header.Get("HX-Target") != "lifecycle-stages" {
		// Desktop row swaps update only <tr>; trigger the shared container
		// refresh so the hidden mobile toggle list stays synchronized if the
		// viewport is resized without reloading.
		w.Header().Set("HX-Trigger-After-Swap", "mobile-stage-updated")
	}
	view := pages.LifecycleStageView{Stage: stage, Environment: env}
	if err := pages.LifecycleStageRow(lc, idx, len(stages), view).
		Render(r.Context(), w); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
	}
}

func boolToInt64(v bool) int64 {
	if v {
		return 1
	}
	return 0
}

func parseLifecycleID(r *http.Request) (int64, error) {
	idStr := chi.URLParam(r, "id")
	return strconv.ParseInt(idStr, 10, 64)
}
