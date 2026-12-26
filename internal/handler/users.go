package handler

import (
	"database/sql"
	"errors"
	"net/http"
	"strconv"
	"strings"

	"github.com/go-chi/chi/v5"

	"durpdeploy/internal/auth"
	"durpdeploy/internal/db"
	"durpdeploy/internal/repository"
	"durpdeploy/internal/roles"
	"durpdeploy/views/pages"
)

const (
	adminUsersPath       = "/admin/users"
	invalidUserIDMessage = "Invalid user ID"
	userNotFoundMessage  = "User not found"
)

// UsersHandler manages /admin/users. All routes are admin-only — the
// RequireRole("admin") middleware on the /admin/* sub-group in
// server.go gates entry.
//
// ponytail: this is admin-only CRUD. The self-delete + "user has
// project members" guards live here (handler-level), not in the
// middleware, so the failure modes are visible at the call site
// (WriteFormError renders a 422 with a clear message). Moving them
// into middleware would only save one line per handler and lose the
// human-readable error path.
type UsersHandler struct {
	repo *repository.Repository
}

func NewUsersHandler(repo *repository.Repository) *UsersHandler {
	return &UsersHandler{repo: repo}
}

// ListUsers renders /admin/users with every user in the system.
func (h *UsersHandler) ListUsers(w http.ResponseWriter, r *http.Request) {
	users, err := h.repo.Queries.ListUsers(r.Context())
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}

	currentUser := auth.UserFromContext(r.Context())
	if err := pages.UsersListPage(
		users,
		currentUser,
		r.URL.Path,
	).Render(r.Context(), w); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
	}
}

// NewUserForm renders the create-user form at /admin/users/new.
func (h *UsersHandler) NewUserForm(w http.ResponseWriter, r *http.Request) {
	if isFragmentRequest(r) {
		if err := pages.UserFormFragment(nil, "", true).
			Render(r.Context(), w); err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
		}
		return
	}
	if err := pages.UserFormPage(nil, "", r.URL.Path, true).
		Render(r.Context(), w); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
	}
}

// CreateUser handles POST /admin/users. Hashes the password with
// argon2id (same path as the CLI `admin create`), then redirects to
// /admin/users without redisplaying the plaintext password.
// The audit middleware records the row as "create_user" via the
// actionMap entry.
func (h *UsersHandler) CreateUser(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}

	email := strings.TrimSpace(r.FormValue("email"))
	name := strings.TrimSpace(r.FormValue("name"))
	role := r.FormValue("role")
	password := r.FormValue("password")
	passwordConfirmation := r.FormValue("password_confirmation")

	errMsg := validateUserFields(
		email, name, role, password, passwordConfirmation, true,
	)
	if errMsg != "" {
		h.renderFormError(
			w,
			r,
			&db.User{Email: email, Name: name, Role: role},
			errMsg,
			true,
		)
		return
	}

	existing, err := h.repo.Queries.GetUserByEmail(r.Context(), email)
	if err == nil && existing.ID != 0 {
		h.renderFormError(
			w, r,
			&db.User{Email: email, Name: name, Role: role},
			"A user with that email already exists",
			true,
		)
		return
	}
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}

	hash, err := auth.HashPassword(password)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}

	_, err = h.repo.Queries.CreateUser(r.Context(), db.CreateUserParams{
		Email:        email,
		PasswordHash: hash,
		Name:         name,
		Role:         role,
	})
	if err != nil {
		if !IsUniqueViolation(err) {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		h.renderFormError(
			w, r,
			&db.User{Email: email, Name: name, Role: role},
			"Could not create user (the email may be taken)",
			true,
		)
		return
	}

	if r.Header.Get(hxRequestHeader) == "true" {
		w.Header().Set(hxRedirectHeader, adminUsersPath)
		w.WriteHeader(http.StatusOK)
		return
	}
	http.Redirect(w, r, adminUsersPath, http.StatusSeeOther)
}

// EditUserForm renders /admin/users/{id}/edit with the user loaded
// from the DB.
func (h *UsersHandler) EditUserForm(w http.ResponseWriter, r *http.Request) {
	id, err := parseUserID(r)
	if err != nil {
		http.Error(w, invalidUserIDMessage, http.StatusBadRequest)
		return
	}

	u, err := h.repo.Queries.GetUserByID(r.Context(), id)
	if errors.Is(err, sql.ErrNoRows) {
		http.Error(w, userNotFoundMessage, http.StatusNotFound)
		return
	}
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}

	if isFragmentRequest(r) {
		if err := pages.UserFormFragment(&u, "", false).
			Render(r.Context(), w); err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
		}
		return
	}
	if err := pages.UserFormPage(&u, "", r.URL.Path, false).
		Render(r.Context(), w); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
	}
}

// UpdateUser handles PUT /admin/users/{id}. Updates name + role, and
// optionally the password (blank = keep current). When the role
// changes, all of the user's sessions are deleted so the new role
// takes effect on the user's next request.
func (h *UsersHandler) UpdateUser(w http.ResponseWriter, r *http.Request) {
	id, err := parseUserID(r)
	if err != nil {
		http.Error(w, invalidUserIDMessage, http.StatusBadRequest)
		return
	}

	target, err := h.repo.Queries.GetUserByID(r.Context(), id)
	if errors.Is(err, sql.ErrNoRows) {
		http.Error(w, userNotFoundMessage, http.StatusNotFound)
		return
	}
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}

	if err := r.ParseForm(); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}

	name := strings.TrimSpace(r.FormValue("name"))
	role := r.FormValue("role")
	password := r.FormValue("password")
	passwordConfirmation := r.FormValue("password_confirmation")

	errMsg := validateUserFields(
		emailKeepCurrent(target.Email),
		name,
		role,
		password,
		passwordConfirmation,
		false,
	)
	if errMsg != "" {
		target.Name = name
		target.Role = role
		h.renderFormError(w, r, &target, errMsg, false)
		return
	}

	if _, err := auth.UpdateAccount(r.Context(), h.repo, db.UpdateUserParams{
		Name: name,
		Role: role,
		ID:   id,
	}, password); err != nil {
		if errors.Is(err, auth.ErrLastAdministrator) {
			target.Name, target.Role = name, role
			h.renderFormError(
				w,
				r,
				&target,
				auth.ErrLastAdministrator.Error(),
				false,
			)
			return
		}
		if errors.Is(err, sql.ErrNoRows) {
			http.NotFound(w, r)
			return
		}
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}

	if r.Header.Get(hxRequestHeader) == "true" {
		w.Header().Set(hxRedirectHeader, adminUsersPath)
		w.WriteHeader(http.StatusOK)
		return
	}
	http.Redirect(w, r, adminUsersPath, http.StatusSeeOther)
}

// DeleteUser handles DELETE /admin/users/{id}. Refuses to delete the
// current user (prevents the "I just deleted the only admin" footgun)
// and refuses to delete a user who still has project_members rows
// (forces the admin to remove project membership first).
//
// ponytail: the project_members check uses ListProjectsForUser which
// is the existing query P1-1 added. No new query needed; an empty
// slice means no memberships. If the project list grows large this
// becomes a SELECT N rows for a 0/1 check — a dedicated
// CountUserProjects query would be cheaper but is YAGNI for 5-10
// users.
func (h *UsersHandler) DeleteUser(w http.ResponseWriter, r *http.Request) {
	id, err := parseUserID(r)
	if err != nil {
		http.Error(w, invalidUserIDMessage, http.StatusBadRequest)
		return
	}

	current := auth.UserFromContext(r.Context())
	if current != nil && current.ID == id {
		http.Error(
			w,
			"You cannot delete your own account",
			http.StatusUnprocessableEntity,
		)
		return
	}

	target, err := h.repo.Queries.GetUserByID(r.Context(), id)
	if errors.Is(err, sql.ErrNoRows) {
		http.Error(w, userNotFoundMessage, http.StatusNotFound)
		return
	}
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}

	directMemberships, err := h.repo.Queries.CountDirectProjectMembersForUser(
		r.Context(), id,
	)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	if directMemberships > 0 {
		http.Error(
			w,
			"User still has project memberships; remove them first",
			http.StatusUnprocessableEntity,
		)
		return
	}

	if err := auth.DeleteAccount(r.Context(), h.repo, id); err != nil {
		if errors.Is(err, auth.ErrLastAdministrator) {
			http.Error(w, err.Error(), http.StatusUnprocessableEntity)
			return
		}
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}

	// Reference the target so the var is "used" (target was loaded for
	// the 404 path and to populate the audit log details).
	_ = target

	if r.Header.Get(hxRequestHeader) == "true" {
		w.Header().Set(hxRedirectHeader, adminUsersPath)
		w.WriteHeader(http.StatusOK)
		return
	}
	http.Redirect(w, r, adminUsersPath, http.StatusSeeOther)
}

// renderFormError centralizes the 422-with-form re-render for both
// the create and update paths. The isNew flag picks the form URL and
// the form's submit label.
func (h *UsersHandler) renderFormError(
	w http.ResponseWriter,
	r *http.Request,
	u *db.User,
	msg string,
	isNew bool,
) {
	WriteFormError(
		w,
		r,
		pages.UserFormFragment(u, msg, isNew),
		pages.UserFormPage(u, msg, r.URL.Path, isNew),
	)
}

// emailKeepCurrent returns a syntactically-valid placeholder so the
// shared validator (which requires a non-empty email) doesn't reject
// a submitted edit form that intentionally didn't touch the email.
// The edit form doesn't carry the email field at all (we don't allow
// email changes in P1), so this value is only used to feed the
// validator — the DB keeps the original.
func emailKeepCurrent(original string) string {
	if original == "" {
		return "placeholder@example.invalid"
	}
	return original
}

// validateUserFields returns "" when valid, otherwise a human-readable
// error message. isNew=true requires a non-empty password; the edit
// path treats a blank password as "keep current".
func validateUserFields(
	email, name, role, password, passwordConfirmation string,
	isNew bool,
) string {
	if email == "" || !strings.Contains(email, "@") {
		return "Email is required and must look like an email"
	}
	if name == "" {
		return "Name is required"
	}
	if !roles.Valid(role) {
		return "Role must be viewer, deployer, maintainer, or admin"
	}
	return validateUserPassword(password, passwordConfirmation, isNew)
}

func validateUserPassword(
	password, passwordConfirmation string,
	isNew bool,
) string {
	if password == "" {
		switch {
		case isNew:
			return "Password is required"
		case passwordConfirmation != "":
			return "New password is required when confirming a password"
		default:
			return ""
		}
	}
	if passwordConfirmation == "" {
		return "Password confirmation is required"
	}
	if len(password) < 8 {
		if isNew {
			return "Password must be at least 8 characters"
		}
		return "New password must be at least 8 characters (blank = keep current)"
	}
	if password != passwordConfirmation {
		return "Passwords do not match"
	}
	return ""
}

func parseUserID(r *http.Request) (int64, error) {
	idStr := chi.URLParam(r, "id")
	return strconv.ParseInt(idStr, 10, 64)
}
