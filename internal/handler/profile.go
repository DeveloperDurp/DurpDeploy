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

const profileSettingsPath = "/settings/profile"

type ProfileHandler struct {
	repo *repository.Repository
}

func NewProfileHandler(repo *repository.Repository) *ProfileHandler {
	return &ProfileHandler{repo: repo}
}

func (h *ProfileHandler) GetProfile(w http.ResponseWriter, r *http.Request) {
	user := auth.UserFromContext(r.Context())
	if user == nil {
		http.Error(w, "Unauthorized", http.StatusUnauthorized)
		return
	}
	h.renderProfile(w, r, *user, "", profileSettingsPath, true)
}

func (h *ProfileHandler) UpdateProfile(w http.ResponseWriter, r *http.Request) {
	user := auth.UserFromContext(r.Context())
	if user == nil {
		http.Error(w, "Unauthorized", http.StatusUnauthorized)
		return
	}
	h.saveProfile(w, r, *user, profileSettingsPath, true)
}

// GetAdminUserPreferences renders GET /admin/users/{id}/preferences.
func (h *ProfileHandler) GetAdminUserPreferences(
	w http.ResponseWriter,
	r *http.Request,
) {
	target, ok := loadAdminTargetUser(w, r, h.repo)
	if !ok {
		return
	}
	action := fmt.Sprintf("/admin/users/%d/preferences", target.ID)
	h.renderProfile(w, r, target, "", action, false)
}

// UpdateAdminUserPreferences handles POST /admin/users/{id}/preferences.
func (h *ProfileHandler) UpdateAdminUserPreferences(
	w http.ResponseWriter,
	r *http.Request,
) {
	target, ok := loadAdminTargetUser(w, r, h.repo)
	if !ok {
		return
	}
	action := fmt.Sprintf("/admin/users/%d/preferences", target.ID)
	h.saveProfile(w, r, target, action, false)
}

func (h *ProfileHandler) renderProfile(
	w http.ResponseWriter,
	r *http.Request,
	target db.User,
	errorMsg, action string,
	isSelf bool,
) {
	page := pages.ProfilePageFor(target, errorMsg, r.URL.Path, action, isSelf)
	if isFragmentRequest(r) {
		page = pages.ProfileContentFor(target, errorMsg, action, isSelf)
	}
	if err := page.Render(r.Context(), w); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
	}
}

func (h *ProfileHandler) saveProfile(
	w http.ResponseWriter,
	r *http.Request,
	target db.User,
	action string,
	isSelf bool,
) {
	theme := strings.TrimSpace(r.PostFormValue("theme"))
	density := strings.TrimSpace(r.PostFormValue("ui_density"))
	if !repository.ValidTheme(theme) || !repository.ValidUIDensity(density) {
		submitted := target
		submitted.Theme = repository.NormalizeTheme(theme)
		submitted.UiDensity = repository.NormalizeUIDensity(density)
		msg := "Choose a valid theme and environment layout"
		if r.Header.Get(hxRequestHeader) == "true" {
			w.Header().Set("HX-Reselect", "unset")
		}
		WriteFormError(
			w,
			r,
			pages.ProfileContentFor(submitted, msg, action, isSelf),
			pages.ProfilePageFor(submitted, msg, r.URL.Path, action, isSelf),
		)
		return
	}
	if !isSelf {
		actor := auth.UserFromContext(r.Context())
		if actor == nil {
			http.Error(w, "Unauthorized", http.StatusUnauthorized)
			return
		}
		err := h.repo.WithTx(r.Context(), func(q *db.Queries) error {
			locked, err := repository.LockAdminTargetUser(
				r.Context(), q, *actor, target.ID,
			)
			if err != nil {
				return err
			}
			_, err = q.UpdateUserPreferences(
				r.Context(),
				db.UpdateUserPreferencesParams{
					Theme:     sql.NullString{String: theme, Valid: true},
					UiDensity: sql.NullString{String: density, Valid: true},
					ID:        locked.ID,
				},
			)
			return err
		})
		if err != nil {
			writeAdminTargetError(w, err)
			return
		}
		audit.SetTargetUser(r, target.ID)
		http.Redirect(w, r, action, http.StatusSeeOther)
		return
	}
	if _, err := h.repo.Queries.UpdateUserPreferences(
		r.Context(),
		db.UpdateUserPreferencesParams{
			Theme:     sql.NullString{String: theme, Valid: true},
			UiDensity: sql.NullString{String: density, Valid: true},
			ID:        target.ID,
		},
	); err != nil {
		http.Error(
			w,
			"Could not save preferences",
			http.StatusInternalServerError,
		)
		return
	}
	http.Redirect(w, r, action, http.StatusSeeOther)
}

func writeAdminTargetError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, repository.ErrAdminTargetForbidden):
		http.Error(w, "Forbidden", http.StatusForbidden)
	case errors.Is(err, sql.ErrNoRows):
		http.Error(w, "User not found", http.StatusNotFound)
	default:
		http.Error(w, "Could not save changes", http.StatusInternalServerError)
	}
}

func loadAdminTargetUser(
	w http.ResponseWriter,
	r *http.Request,
	repo *repository.Repository,
) (db.User, bool) {
	actor := auth.UserFromContext(r.Context())
	if actor == nil {
		http.Error(w, "Unauthorized", http.StatusUnauthorized)
		return db.User{}, false
	}
	id, err := strconv.ParseInt(chi.URLParam(r, "id"), 10, 64)
	if err != nil {
		http.Error(w, "Invalid user ID", http.StatusBadRequest)
		return db.User{}, false
	}
	target, err := repo.Queries.GetUserByID(r.Context(), id)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			http.Error(w, "User not found", http.StatusNotFound)
			return db.User{}, false
		}
		http.Error(w, "Could not load user", http.StatusInternalServerError)
		return db.User{}, false
	}
	if !auth.ValidateAdminTargetUser(*actor, target) {
		http.Error(w, "Forbidden", http.StatusForbidden)
		return db.User{}, false
	}
	return target, true
}
