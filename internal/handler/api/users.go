package api

import (
	"database/sql"
	"errors"
	"net/http"
	"strconv"

	"github.com/go-chi/chi/v5"

	"durpdeploy/internal/audit"
	"durpdeploy/internal/auth"
	"durpdeploy/internal/db"
	"durpdeploy/internal/repository"
)

const invalidUserIDMessage = "Invalid user ID"

type UserHandler struct {
	repo *repository.Repository
}

func NewUserHandler(repo *repository.Repository) *UserHandler {
	return &UserHandler{repo: repo}
}

func NewUsersHandler(repo *repository.Repository) *UserHandler {
	return NewUserHandler(repo)
}

type userRequest struct {
	Email    string `json:"email"`
	Name     string `json:"name"`
	Password string `json:"password"`
	Role     string `json:"role"`
}

type userResponse struct {
	ID              int64  `json:"id"`
	Email           string `json:"email"`
	Name            string `json:"name"`
	Role            string `json:"role"`
	Theme           string `json:"theme,omitempty"`
	UIDensity       string `json:"ui_density,omitempty"`
	OneTimePassword string `json:"one_time_password,omitempty"`
}

type userPreferencesRequest struct {
	Theme     *string `json:"theme"`
	UIDensity *string `json:"ui_density"`
}

// swagger:route GET /admin/users admin-users adminListUsers
//
// List all users.
//
//	Produces:
//	- application/json
//
//
//	Security:
//	  bearer:
//
//	Responses:
//	  200: body:UserListResponse
//	  401: body:UnauthorizedError
//	  403: body:ForbiddenError
//	  500: body:ServerError
func (h *UserHandler) ListUsers(w http.ResponseWriter, r *http.Request) {
	limit, offset, ok := parsePagination(w, r)
	if !ok {
		return
	}

	rows, err := h.repo.Queries.ListUsersPaginated(
		r.Context(),
		db.ListUsersPaginatedParams{
			Limit:  limit,
			Offset: offset,
		},
	)
	if err != nil {
		RespondError(w, http.StatusInternalServerError, err.Error())
		return
	}

	total, err := h.repo.Queries.CountUsers(r.Context())
	if err != nil {
		RespondError(w, http.StatusInternalServerError, err.Error())
		return
	}

	resp := make([]userResponse, len(rows))
	for i, u := range rows {
		resp[i] = userResponse{
			ID:    u.ID,
			Email: u.Email,
			Name:  u.Name,
			Role:  u.Role,
		}
	}
	items := make([]any, len(resp))
	for i, ru := range resp {
		items[i] = ru
	}
	RespondJSON(w, http.StatusOK, PaginatedResponse{
		Items:  items,
		Total:  total,
		Limit:  limit,
		Offset: offset,
	})
}

// swagger:route POST /admin/users admin-users adminCreateUser
//
// Create a user.
//
//	Consumes:
//	- application/json
//
//	Produces:
//	- application/json
//
//
//	Security:
//	  bearer:
//
//	Responses:
//	  413: body:RequestEntityTooLargeError
//	  201: body:User
//	  400: body:BadRequestError
//	  401: body:UnauthorizedError
//	  403: body:ForbiddenError
//	  409: body:ConflictError
//	  422: body:ValidationError
//	  500: body:ServerError
func (h *UserHandler) CreateUser(w http.ResponseWriter, r *http.Request) {
	var req userRequest
	if !readJSONBool(w, r, &req) {
		return
	}
	if req.Email == "" || req.Name == "" || req.Password == "" {
		RespondError(
			w,
			http.StatusUnprocessableEntity,
			"email, name, and password are required",
		)
		return
	}
	if !isValidRole(req.Role) {
		RespondError(w, http.StatusBadRequest, "invalid role")
		return
	}

	hash, err := auth.HashPassword(req.Password)
	if err != nil {
		RespondError(w, http.StatusInternalServerError, err.Error())
		return
	}

	user, err := h.repo.Queries.CreateUser(r.Context(), db.CreateUserParams{
		Email:        req.Email,
		Name:         req.Name,
		PasswordHash: hash,
		Role:         req.Role,
	})
	if err != nil {
		if isUniqueViolation(err) {
			RespondError(
				w,
				http.StatusConflict,
				"A user with this email already exists",
			)
			return
		}
		RespondError(w, http.StatusInternalServerError, err.Error())
		return
	}
	RespondJSON(w, http.StatusCreated, userResponse{
		ID:              user.ID,
		Email:           user.Email,
		Name:            user.Name,
		Role:            user.Role,
		OneTimePassword: req.Password,
	})
}

// swagger:route GET /admin/users/{id} admin-users adminGetUser
//
// Get a user.
//
//	Produces:
//	- application/json
//
//
//	Security:
//	  bearer:
//
//	Responses:
//
// 413: body:RequestEntityTooLargeError
//
//	200: body:User
//	400: body:BadRequestError
//	401: body:UnauthorizedError
//	403: body:ForbiddenError
//	404: body:NotFoundError
//	500: body:ServerError
func (h *UserHandler) GetUser(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(chi.URLParam(r, "id"), 10, 64)
	if err != nil {
		RespondError(w, http.StatusBadRequest, invalidUserIDMessage)
		return
	}

	user, err := h.repo.Queries.GetUserByID(r.Context(), id)
	if err != nil {
		if err == sql.ErrNoRows {
			RespondError(w, http.StatusNotFound, "User not found")
			return
		}
		RespondError(w, http.StatusInternalServerError, err.Error())
		return
	}
	RespondJSON(
		w,
		http.StatusOK,
		userResponse{
			ID:    user.ID,
			Email: user.Email,
			Name:  user.Name,
			Role:  user.Role,
		},
	)
}

// swagger:route PUT /admin/users/{id} admin-users adminUpdateUser
//
// Update a user.
//
// Provide name and role for every update. An omitted or invalid role returns 422.
// Password is optional.
// A local update that removes the final administrator role returns 422.
//
//	Consumes:
//	- application/json
//
//	Produces:
//	- application/json
//
//
//	Security:
//	  bearer:
//
//	Responses:
//	  413: body:RequestEntityTooLargeError
//	  200: body:User
//	  400: body:BadRequestError
//	  401: body:UnauthorizedError
//	  403: body:ForbiddenError
//	  404: body:NotFoundError
//	  409: body:ConflictError
//	  422: body:ValidationError
//	  500: body:ServerError
func (h *UserHandler) UpdateUser(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(chi.URLParam(r, "id"), 10, 64)
	if err != nil {
		RespondError(w, http.StatusBadRequest, invalidUserIDMessage)
		return
	}

	var req userRequest
	if !readJSONBool(w, r, &req) {
		return
	}
	if req.Name == "" {
		RespondError(w, http.StatusUnprocessableEntity, "name is required")
		return
	}
	if !isValidRole(req.Role) {
		RespondError(w, http.StatusUnprocessableEntity, "invalid role")
		return
	}

	user, err := auth.UpdateAccount(r.Context(), h.repo, db.UpdateUserParams{
		ID:   id,
		Name: req.Name,
		Role: req.Role,
	}, req.Password)
	if err != nil {
		if errors.Is(err, auth.ErrLastAdministrator) {
			RespondError(
				w,
				http.StatusUnprocessableEntity,
				auth.ErrLastAdministrator.Error(),
			)
			return
		}
		if errors.Is(err, sql.ErrNoRows) {
			RespondError(w, http.StatusNotFound, "User not found")
			return
		}
		RespondError(w, http.StatusInternalServerError, err.Error())
		return
	}
	RespondJSON(
		w,
		http.StatusOK,
		userResponse{
			ID:    user.ID,
			Email: user.Email,
			Name:  user.Name,
			Role:  user.Role,
		},
	)
}

// swagger:route DELETE /admin/users/{id} admin-users adminDeleteUser
//
// Delete a user.
//
// A local deletion that removes the final administrator returns 422.
// Self-deletion remains forbidden.
//
//	Security:
//	  bearer:
//
//	Responses:
//	  413: body:RequestEntityTooLargeError
//	  204: body:EmptyResponse
//	  400: body:BadRequestError
//	  401: body:UnauthorizedError
//	  403: body:ForbiddenError
//	  422: body:ValidationError
//	  500: body:ServerError
func (h *UserHandler) DeleteUser(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(chi.URLParam(r, "id"), 10, 64)
	if err != nil {
		RespondError(w, http.StatusBadRequest, invalidUserIDMessage)
		return
	}

	// Defense-in-depth: even though this route is admin-gated by
	// RequireRole("admin") on the aar sub-group, refuse to delete
	// the bearer token's own user. An admin who deletes themselves
	// from a CLI token still has a live session, but a 5-line check
	// is cheaper than a 3am "I just locked everyone out" page.
	if caller := auth.UserFromContext(
		r.Context(),
	); caller != nil &&
		caller.ID == id {
		RespondError(w, http.StatusForbidden, "cannot delete your own user")
		return
	}

	if err := auth.DeleteAccount(r.Context(), h.repo, id); err != nil {
		if errors.Is(err, auth.ErrLastAdministrator) {
			RespondError(w, http.StatusUnprocessableEntity, err.Error())
			return
		}
		RespondError(w, http.StatusInternalServerError, err.Error())
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// swagger:route GET /users/me users getCurrentUser
//
// Get the currently authenticated user.
//
//	Produces:
//	- application/json
//
//
//	Security:
//	  bearer:
//
//	Responses:
//	  200: body:User
//	  401: body:UnauthorizedError
//	  500: body:ServerError
func (h *UserHandler) GetCurrentUser(w http.ResponseWriter, r *http.Request) {
	user := auth.UserFromContext(r.Context())
	if user == nil {
		RespondError(w, http.StatusUnauthorized, "Not authenticated")
		return
	}
	resp := userResponse{
		ID:    user.ID,
		Email: user.Email,
		Name:  user.Name,
		Role:  user.Role,
	}
	if auth.IsUnrestrictedGlobalToken(r.Context()) {
		resp.Theme = repository.NormalizeTheme(user.Theme)
		resp.UIDensity = repository.NormalizeUIDensity(user.UiDensity)
	}
	RespondJSON(w, http.StatusOK, resp)
}

// swagger:route GET /users/me/preferences users getCurrentUserPreferences
//
// Get display preferences for the currently authenticated user.
//
//	Produces:
//	- application/json
//
//
//	Security:
//	  bearer:
//
//	Responses:
//	  200: body:UserPreferences
//	  401: body:UnauthorizedError
//	  403: body:ForbiddenError
//	  500: body:ServerError
//
// GetCurrentUserPreferences returns display preferences for the caller.
func (h *UserHandler) GetCurrentUserPreferences(
	w http.ResponseWriter,
	r *http.Request,
) {
	user := auth.UserFromContext(r.Context())
	if user == nil {
		RespondError(w, http.StatusUnauthorized, "Not authenticated")
		return
	}
	RespondJSON(w, http.StatusOK, repository.UserPreferences{
		Theme:     repository.NormalizeTheme(user.Theme),
		UIDensity: repository.NormalizeUIDensity(user.UiDensity),
	})
}

// swagger:route GET /admin/users/{id}/preferences admin-users adminGetUserPreferences
//
// Get display preferences for a non-admin user (admin only).
//
//	Produces:
//	- application/json
//
//	Security:
//	  bearer:
//
//	Responses:
//	  200: body:UserPreferences
//	  400: body:BadRequestError
//	  401: body:UnauthorizedError
//	  403: body:ForbiddenError
//	  404: body:NotFoundError
//	  500: body:ServerError
func (h *UserHandler) GetAdminUserPreferences(
	w http.ResponseWriter,
	r *http.Request,
) {
	target, ok := loadAdminTargetUser(w, r, h.repo)
	if !ok {
		return
	}
	RespondJSON(w, http.StatusOK, repository.UserPreferences{
		Theme:     repository.NormalizeTheme(target.Theme),
		UIDensity: repository.NormalizeUIDensity(target.UiDensity),
	})
}

// swagger:route PUT /users/me/preferences users updateCurrentUserPreferences
//
// Update display preferences for the currently authenticated user.
//
//	Consumes:
//	- application/json
//
//	Produces:
//	- application/json
//
//
//	Security:
//	  bearer:
//
//	Responses:
//	  413: body:RequestEntityTooLargeError
//	  200: body:UserPreferences
//	  400: body:BadRequestError
//	  401: body:UnauthorizedError
//	  403: body:ForbiddenError
//	  422: body:ValidationError
//	  500: body:ServerError
func (h *UserHandler) UpdateCurrentUserPreferences(
	w http.ResponseWriter,
	r *http.Request,
) {
	user := auth.UserFromContext(r.Context())
	if user == nil {
		RespondError(w, http.StatusUnauthorized, "Not authenticated")
		return
	}
	h.updateUserPreferences(w, r, *user, false)
}

// swagger:route PUT /admin/users/{id}/preferences admin-users adminUpdateUserPreferences
//
// Update display preferences for a non-admin user (admin only).
//
//	Consumes:
//	- application/json
//
//	Produces:
//	- application/json
//
//	Security:
//	  bearer:
//
//	Responses:
//	  413: body:RequestEntityTooLargeError
//	  200: body:UserPreferences
//	  400: body:BadRequestError
//	  401: body:UnauthorizedError
//	  403: body:ForbiddenError
//	  404: body:NotFoundError
//	  422: body:ValidationError
//	  500: body:ServerError
func (h *UserHandler) UpdateAdminUserPreferences(
	w http.ResponseWriter,
	r *http.Request,
) {
	target, ok := loadAdminTargetUser(w, r, h.repo)
	if !ok {
		return
	}
	h.updateUserPreferences(w, r, target, true)
}

func (h *UserHandler) updateUserPreferences(
	w http.ResponseWriter,
	r *http.Request,
	target db.User,
	adminTarget bool,
) {
	var req userPreferencesRequest
	if !readJSONBool(w, r, &req) {
		return
	}
	var themeParam, densityParam sql.NullString
	if req.Theme != nil {
		theme := trimSpace(*req.Theme)
		if !repository.ValidTheme(theme) {
			RespondError(
				w,
				http.StatusUnprocessableEntity,
				"theme must be mocha or light",
			)
			return
		}
		themeParam = sql.NullString{String: theme, Valid: true}
	}
	if req.UIDensity != nil {
		density := trimSpace(*req.UIDensity)
		if !repository.ValidUIDensity(density) {
			RespondError(
				w,
				http.StatusUnprocessableEntity,
				"ui_density must be relaxed or compact",
			)
			return
		}
		densityParam = sql.NullString{String: density, Valid: true}
	}
	var updated db.UpdateUserPreferencesRow
	if adminTarget {
		actor := auth.UserFromContext(r.Context())
		if actor == nil {
			RespondError(w, http.StatusUnauthorized, "Not authenticated")
			return
		}
		err := h.repo.WithTx(r.Context(), func(q *db.Queries) error {
			locked, err := repository.LockAdminTargetUser(
				r.Context(), q, *actor, target.ID,
			)
			if err != nil {
				return err
			}
			updated, err = q.UpdateUserPreferences(
				r.Context(),
				db.UpdateUserPreferencesParams{
					Theme:     themeParam,
					UiDensity: densityParam,
					ID:        locked.ID,
				},
			)
			return err
		})
		if err != nil {
			writeAdminTargetAPIError(w, err, "could not save preferences")
			return
		}
		audit.SetTargetUser(r, target.ID)
	} else {
		var err error
		updated, err = h.repo.Queries.UpdateUserPreferences(
			r.Context(),
			db.UpdateUserPreferencesParams{
				Theme:     themeParam,
				UiDensity: densityParam,
				ID:        target.ID,
			},
		)
		if err != nil {
			RespondError(
				w,
				http.StatusInternalServerError,
				"could not save preferences",
			)
			return
		}
	}
	RespondJSON(w, http.StatusOK, repository.UserPreferences{
		Theme:     repository.NormalizeTheme(updated.Theme),
		UIDensity: repository.NormalizeUIDensity(updated.UiDensity),
	})
}

func writeAdminTargetAPIError(
	w http.ResponseWriter, err error, fallback string,
) {
	switch {
	case errors.Is(err, repository.ErrAdminTargetForbidden):
		RespondError(w, http.StatusForbidden, "forbidden")
	case errors.Is(err, sql.ErrNoRows):
		RespondError(w, http.StatusNotFound, "not found")
	default:
		RespondError(w, http.StatusInternalServerError, fallback)
	}
}

func loadAdminTargetUser(
	w http.ResponseWriter,
	r *http.Request,
	repo *repository.Repository,
) (db.User, bool) {
	actor := auth.UserFromContext(r.Context())
	if actor == nil {
		RespondError(w, http.StatusUnauthorized, "Not authenticated")
		return db.User{}, false
	}
	token := auth.TokenFromContext(r.Context())
	if token != nil &&
		(token.Scope != repository.TokenScopeGlobal || token.Role != "") {
		RespondError(
			w,
			http.StatusForbidden,
			"restricted tokens cannot manage user settings or tokens",
		)
		return db.User{}, false
	}
	id, err := strconv.ParseInt(chi.URLParam(r, "id"), 10, 64)
	if err != nil {
		RespondError(w, http.StatusBadRequest, invalidUserIDMessage)
		return db.User{}, false
	}
	target, err := repo.Queries.GetUserByID(r.Context(), id)
	if err != nil {
		if err == sql.ErrNoRows {
			RespondError(w, http.StatusNotFound, "User not found")
			return db.User{}, false
		}
		RespondError(
			w, http.StatusInternalServerError, "could not load user",
		)
		return db.User{}, false
	}
	if !auth.ValidateAdminTargetUser(*actor, target) {
		RespondError(w, http.StatusForbidden, "forbidden")
		return db.User{}, false
	}
	return target, true
}
