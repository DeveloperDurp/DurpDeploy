package handler

import (
	"database/sql"
	"net/http"
	"strings"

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
	page := pages.ProfilePage(*user, "", r.URL.Path)
	if isFragmentRequest(r) {
		page = pages.ProfileContent(*user, "")
	}
	if err := page.Render(r.Context(), w); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
	}
}

func (h *ProfileHandler) UpdateProfile(w http.ResponseWriter, r *http.Request) {
	user := auth.UserFromContext(r.Context())
	if user == nil {
		http.Error(w, "Unauthorized", http.StatusUnauthorized)
		return
	}
	theme := strings.TrimSpace(r.PostFormValue("theme"))
	density := strings.TrimSpace(r.PostFormValue("ui_density"))
	if !repository.ValidTheme(theme) || !repository.ValidUIDensity(density) {
		submitted := *user
		submitted.Theme = repository.NormalizeTheme(theme)
		submitted.UiDensity = repository.NormalizeUIDensity(density)
		msg := "Choose a valid theme and environment layout"
		if r.Header.Get(hxRequestHeader) == "true" {
			w.Header().Set("HX-Reselect", "unset")
		}
		WriteFormError(
			w,
			r,
			pages.ProfileContent(submitted, msg),
			pages.ProfilePage(submitted, msg, r.URL.Path),
		)
		return
	}
	if _, err := h.repo.Queries.UpdateUserPreferences(
		r.Context(),
		db.UpdateUserPreferencesParams{
			Theme:     sql.NullString{String: theme, Valid: true},
			UiDensity: sql.NullString{String: density, Valid: true},
			ID:        user.ID,
		},
	); err != nil {
		http.Error(
			w,
			"Could not save preferences",
			http.StatusInternalServerError,
		)
		return
	}
	http.Redirect(w, r, profileSettingsPath, http.StatusSeeOther)
}
