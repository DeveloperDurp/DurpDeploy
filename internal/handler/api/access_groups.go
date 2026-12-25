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
	"durpdeploy/internal/handler"
	"durpdeploy/internal/repository"
)

const (
	invalidAccessGroupIDMessage = "Invalid access group ID"
	invalidMappingIDMessage     = "Invalid mapping ID"
	accessGroupNotFoundMessage  = "Access group not found"
	mappingNotFoundMessage      = "OIDC mapping not found"
)

type AccessGroupHandler struct {
	repo *repository.Repository
}

func NewAccessGroupHandler(repo *repository.Repository) *AccessGroupHandler {
	return &AccessGroupHandler{repo: repo}
}

type accessGroupRequest struct {
	Name        string `json:"name"`
	Description string `json:"description"`
}

type accessGroupMemberRequest struct {
	UserID int64 `json:"user_id"`
}

type oidcGroupMappingRequest struct {
	Issuer        string `json:"issuer"`
	ProviderGroup string `json:"provider_group"`
	Enabled       *bool  `json:"enabled"`
}

type projectAccessGroupRequest struct {
	AccessGroupID int64  `json:"access_group_id"`
	Role          string `json:"role"`
}

type projectAccessGroupRoleRequest struct {
	Role string `json:"role"`
}

// swagger:route GET /access-groups access-groups listAccessGroups
//
// List access groups. Requires a global administrator.
//
// Produces:
// - application/json
// Security:
//
//	bearer:
//
// Responses:
//
//	200: body:PaginatedResponse
//	400: body:BadRequestError
//	401: body:UnauthorizedError
//	403: body:ForbiddenError
//	500: body:ServerError
func (h *AccessGroupHandler) ListGroups(
	w http.ResponseWriter,
	r *http.Request,
) {
	limit, offset, ok := parsePagination(w, r)
	if !ok {
		return
	}
	groups, err := h.repo.Queries.ListAccessGroupsPaginated(
		r.Context(),
		db.ListAccessGroupsPaginatedParams{
			Limit:  limit,
			Offset: offset,
		},
	)
	if err != nil {
		RespondError(w, http.StatusInternalServerError, err.Error())
		return
	}
	total, err := h.repo.Queries.CountAccessGroups(r.Context())
	if err != nil {
		RespondError(w, http.StatusInternalServerError, err.Error())
		return
	}
	items := make([]any, len(groups))
	for i, g := range groups {
		items[i] = g
	}
	RespondJSON(w, http.StatusOK, PaginatedResponse{
		Items:  items,
		Total:  total,
		Limit:  limit,
		Offset: offset,
	})
}

// swagger:route POST /access-groups access-groups createAccessGroup
//
// Create an access group. Requires a global administrator.
//
// Consumes:
// - application/json
// Produces:
// - application/json
// Security:
//
//	bearer:
//
// Responses:
//
//	201: body:AccessGroupResponse
//	400: body:BadRequestError
//	401: body:UnauthorizedError
//	403: body:ForbiddenError
//	409: body:ConflictError
//	422: body:ValidationError
//	500: body:ServerError
func (h *AccessGroupHandler) CreateGroup(
	w http.ResponseWriter,
	r *http.Request,
) {
	var req accessGroupRequest
	if !readJSONBool(w, r, &req) {
		return
	}
	group, err := h.repo.SaveAccessGroup(
		r.Context(), 0, req.Name, req.Description,
	)
	if err != nil {
		respondAccessGroupError(w, err)
		return
	}
	audit.SetAccessGroupChange(r, map[string]any{
		"access_group_id": group.ID,
		"name":            group.Name,
	})
	RespondJSON(w, http.StatusCreated, group)
}

// swagger:route GET /access-groups/{groupId} access-groups getAccessGroup
//
// Get an access group. Requires a global administrator.
//
// Produces:
// - application/json
// Security:
//
//	bearer:
//
// Responses:
//
//	200: body:AccessGroupResponse
//	400: body:BadRequestError
//	401: body:UnauthorizedError
//	403: body:ForbiddenError
//	404: body:NotFoundError
//	500: body:ServerError
func (h *AccessGroupHandler) GetGroup(
	w http.ResponseWriter,
	r *http.Request,
) {
	groupID, ok := parseParamOrError(
		w,
		r,
		"groupId",
		invalidAccessGroupIDMessage,
	)
	if !ok {
		return
	}
	group, err := h.repo.Queries.GetAccessGroup(r.Context(), groupID)
	if err != nil {
		respondAccessGroupError(w, err)
		return
	}
	RespondJSON(w, http.StatusOK, group)
}

// swagger:route PUT /access-groups/{groupId} access-groups updateAccessGroup
//
// Update an access group. Requires a global administrator.
//
// Consumes:
// - application/json
// Produces:
// - application/json
// Security:
//
//	bearer:
//
// Responses:
//
//	200: body:AccessGroupResponse
//	400: body:BadRequestError
//	401: body:UnauthorizedError
//	403: body:ForbiddenError
//	404: body:NotFoundError
//	409: body:ConflictError
//	422: body:ValidationError
//	500: body:ServerError
func (h *AccessGroupHandler) UpdateGroup(
	w http.ResponseWriter,
	r *http.Request,
) {
	groupID, ok := parseParamOrError(
		w,
		r,
		"groupId",
		invalidAccessGroupIDMessage,
	)
	if !ok {
		return
	}
	var req accessGroupRequest
	if !readJSONBool(w, r, &req) {
		return
	}
	group, err := h.repo.SaveAccessGroup(
		r.Context(), groupID, req.Name, req.Description,
	)
	if err != nil {
		respondAccessGroupError(w, err)
		return
	}
	audit.SetAccessGroupChange(r, map[string]any{
		"access_group_id": group.ID,
		"name":            group.Name,
	})
	RespondJSON(w, http.StatusOK, group)
}

// swagger:route DELETE /access-groups/{groupId} access-groups deleteAccessGroup
//
// Delete an access group. Requires a global administrator.
//
// Security:
//
//	bearer:
//
// Responses:
//
//	204: body:EmptyResponse
//	400: body:BadRequestError
//	401: body:UnauthorizedError
//	403: body:ForbiddenError
//	404: body:NotFoundError
//	500: body:ServerError
func (h *AccessGroupHandler) DeleteGroup(
	w http.ResponseWriter,
	r *http.Request,
) {
	groupID, ok := parseParamOrError(
		w,
		r,
		"groupId",
		invalidAccessGroupIDMessage,
	)
	if !ok {
		return
	}
	deleted, err := h.repo.DeleteAccessGroup(r.Context(), groupID)
	if err != nil {
		RespondError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if deleted == 0 {
		RespondError(w, http.StatusNotFound, accessGroupNotFoundMessage)
		return
	}
	audit.SetAccessGroupChange(r, map[string]any{
		"access_group_id": groupID,
	})
	w.WriteHeader(http.StatusNoContent)
}

// swagger:route GET /access-groups/{groupId}/members access-groups listAccessGroupMembers
//
// List local and OIDC-synchronized members of an access group. Requires a global administrator.
//
// Produces:
// - application/json
// Security:
//
//	bearer:
//
// Responses:
//
//	200: body:PaginatedResponse
//	400: body:BadRequestError
//	401: body:UnauthorizedError
//	403: body:ForbiddenError
//	404: body:NotFoundError
//	500: body:ServerError
func (h *AccessGroupHandler) ListMembers(
	w http.ResponseWriter,
	r *http.Request,
) {
	groupID, ok := parseParamOrError(
		w,
		r,
		"groupId",
		invalidAccessGroupIDMessage,
	)
	if !ok {
		return
	}
	if _, err := h.repo.Queries.GetAccessGroup(r.Context(), groupID); err != nil {
		respondAccessGroupError(w, err)
		return
	}
	limit, offset, ok := parsePagination(w, r)
	if !ok {
		return
	}
	members, err := h.repo.Queries.ListAccessGroupMembersPaginated(
		r.Context(),
		db.ListAccessGroupMembersPaginatedParams{
			AccessGroupID: groupID,
			Limit:         limit,
			Offset:        offset,
		},
	)
	if err != nil {
		RespondError(w, http.StatusInternalServerError, err.Error())
		return
	}
	total, err := h.repo.Queries.CountAccessGroupMembers(r.Context(), groupID)
	if err != nil {
		RespondError(w, http.StatusInternalServerError, err.Error())
		return
	}
	items := make([]any, len(members))
	for i, m := range members {
		var mappingID *int64
		if m.OidcMappingID.Valid {
			v := m.OidcMappingID.Int64
			mappingID = &v
		}
		var issuer, providerGroup *string
		if m.OidcIssuer.Valid {
			v := m.OidcIssuer.String
			issuer = &v
		}
		if m.OidcProviderGroup.Valid {
			v := m.OidcProviderGroup.String
			providerGroup = &v
		}
		var mappingEnabled *int64
		if m.OidcMappingEnabled.Valid {
			v := m.OidcMappingEnabled.Int64
			mappingEnabled = &v
		}
		items[i] = swaggerAccessGroupMemberListItem{
			ID:                 m.ID,
			AccessGroupID:      m.AccessGroupID,
			UserID:             m.UserID,
			SourceKind:         m.SourceKind,
			OIDCMappingID:      mappingID,
			CreatedAt:          m.CreatedAt,
			UserName:           m.UserName,
			UserEmail:          m.UserEmail,
			UserGlobalRole:     m.UserGlobalRole,
			OIDCIssuer:         issuer,
			OIDCProviderGroup:  providerGroup,
			OIDCMappingEnabled: mappingEnabled,
		}
	}
	RespondJSON(w, http.StatusOK, PaginatedResponse{
		Items:  items,
		Total:  total,
		Limit:  limit,
		Offset: offset,
	})
}

// swagger:route POST /access-groups/{groupId}/members access-groups addAccessGroupMember
//
// Add a local member to an access group. Requires a global administrator.
//
// Consumes:
// - application/json
// Produces:
// - application/json
// Security:
//
//	bearer:
//
// Responses:
//
//	201: body:AccessGroupMemberResponse
//	400: body:BadRequestError
//	401: body:UnauthorizedError
//	403: body:ForbiddenError
//	404: body:NotFoundError
//	409: body:ConflictError
//	422: body:ValidationError
//	500: body:ServerError
func (h *AccessGroupHandler) AddMember(
	w http.ResponseWriter,
	r *http.Request,
) {
	groupID, ok := parseParamOrError(
		w,
		r,
		"groupId",
		invalidAccessGroupIDMessage,
	)
	if !ok {
		return
	}
	var req accessGroupMemberRequest
	if !readJSONBool(w, r, &req) {
		return
	}
	if req.UserID <= 0 {
		RespondError(w, http.StatusUnprocessableEntity, "user_id is required")
		return
	}
	member, err := h.repo.AddAccessGroupLocalMember(
		r.Context(), groupID, req.UserID,
	)
	if err != nil {
		respondAccessGroupError(w, err)
		return
	}
	audit.SetAccessGroupChange(r, map[string]any{
		"access_group_id": groupID,
		"user_id":         req.UserID,
		"source_kind":     repository.AccessGroupSourceLocal,
	})
	RespondJSON(w, http.StatusCreated, toAccessGroupMemberResponse(member))
}

// swagger:route DELETE /access-groups/{groupId}/members/{userId} access-groups removeAccessGroupMember
//
// Remove a local member from an access group without removing OIDC-managed memberships.
// Requires a global administrator.
//
// Security:
//
//	bearer:
//
// Responses:
//
//	204: body:EmptyResponse
//	400: body:BadRequestError
//	401: body:UnauthorizedError
//	403: body:ForbiddenError
//	404: body:NotFoundError
//	500: body:ServerError
func (h *AccessGroupHandler) RemoveMember(
	w http.ResponseWriter,
	r *http.Request,
) {
	groupID, ok := parseParamOrError(
		w,
		r,
		"groupId",
		invalidAccessGroupIDMessage,
	)
	if !ok {
		return
	}
	userID, ok := parseParamOrError(w, r, "userId", "Invalid user ID")
	if !ok {
		return
	}
	deleted, err := h.repo.RemoveAccessGroupLocalMember(
		r.Context(), groupID, userID,
	)
	if err != nil {
		RespondError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if deleted == 0 {
		RespondError(w, http.StatusNotFound, "Local group member not found")
		return
	}
	audit.SetAccessGroupChange(r, map[string]any{
		"access_group_id": groupID,
		"user_id":         userID,
		"source_kind":     repository.AccessGroupSourceLocal,
	})
	w.WriteHeader(http.StatusNoContent)
}

// swagger:route GET /access-groups/{groupId}/oidc-mappings access-groups listOIDCGroupMappings
//
// List OIDC provider-group mappings for an access group. Requires a global administrator.
//
// Produces:
// - application/json
// Security:
//
//	bearer:
//
// Responses:
//
//	200: body:OIDCGroupMappingListResponse
//	400: body:BadRequestError
//	401: body:UnauthorizedError
//	403: body:ForbiddenError
//	404: body:NotFoundError
//	500: body:ServerError
func (h *AccessGroupHandler) ListMappings(
	w http.ResponseWriter,
	r *http.Request,
) {
	groupID, ok := parseParamOrError(
		w,
		r,
		"groupId",
		invalidAccessGroupIDMessage,
	)
	if !ok {
		return
	}
	if _, err := h.repo.Queries.GetAccessGroup(r.Context(), groupID); err != nil {
		respondAccessGroupError(w, err)
		return
	}
	mappings, err := h.repo.Queries.ListOIDCAccessGroupMappings(
		r.Context(), groupID,
	)
	if err != nil {
		RespondError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if mappings == nil {
		mappings = []db.OidcAccessGroupMapping{}
	}
	RespondJSON(w, http.StatusOK, mappings)
}

// swagger:route POST /access-groups/{groupId}/oidc-mappings access-groups createOIDCGroupMapping
//
// Map an exact OIDC provider group for an issuer to this access group. Requires a global administrator.
//
// Consumes:
// - application/json
// Produces:
// - application/json
// Security:
//
//	bearer:
//
// Responses:
//
//	201: body:OIDCGroupMappingResponse
//	400: body:BadRequestError
//	401: body:UnauthorizedError
//	403: body:ForbiddenError
//	404: body:NotFoundError
//	409: body:ConflictError
//	422: body:ValidationError
//	500: body:ServerError
func (h *AccessGroupHandler) CreateMapping(
	w http.ResponseWriter,
	r *http.Request,
) {
	groupID, ok := parseParamOrError(
		w,
		r,
		"groupId",
		invalidAccessGroupIDMessage,
	)
	if !ok {
		return
	}
	var req oidcGroupMappingRequest
	if !readJSONBool(w, r, &req) {
		return
	}
	enabled := true
	if req.Enabled != nil {
		enabled = *req.Enabled
	}
	mapping, err := h.repo.CreateOIDCAccessGroupMapping(
		r.Context(), groupID, req.Issuer, req.ProviderGroup, enabled,
	)
	if err != nil {
		respondAccessGroupError(w, err)
		return
	}
	audit.SetAccessGroupChange(r, map[string]any{
		"access_group_id": groupID,
		"mapping_id":      mapping.ID,
		"issuer":          mapping.Issuer,
		"enabled":         mapping.Enabled == 1,
	})
	RespondJSON(w, http.StatusCreated, mapping)
}

// swagger:route PUT /access-groups/{groupId}/oidc-mappings/{mappingId} access-groups updateOIDCGroupMapping
//
// Update an OIDC provider-group mapping. Disabling or retargeting immediately removes its synchronized memberships.
// Requires a global administrator.
//
// Consumes:
// - application/json
// Produces:
// - application/json
// Security:
//
//	bearer:
//
// Responses:
//
//	200: body:OIDCGroupMappingResponse
//	400: body:BadRequestError
//	401: body:UnauthorizedError
//	403: body:ForbiddenError
//	404: body:NotFoundError
//	409: body:ConflictError
//	422: body:ValidationError
//	500: body:ServerError
func (h *AccessGroupHandler) UpdateMapping(
	w http.ResponseWriter,
	r *http.Request,
) {
	groupID, ok := parseParamOrError(
		w,
		r,
		"groupId",
		invalidAccessGroupIDMessage,
	)
	if !ok {
		return
	}
	mappingID, ok := parseParamOrError(
		w,
		r,
		"mappingId",
		invalidMappingIDMessage,
	)
	if !ok {
		return
	}
	var req oidcGroupMappingRequest
	if !readJSONBool(w, r, &req) {
		return
	}
	enabled := true
	if req.Enabled != nil {
		enabled = *req.Enabled
	}
	mapping, revoked, err := h.repo.UpdateOIDCAccessGroupMapping(
		r.Context(), groupID, mappingID, req.Issuer, req.ProviderGroup, enabled,
	)
	if err != nil {
		respondAccessGroupError(w, err)
		return
	}
	audit.SetAccessGroupChange(r, map[string]any{
		"access_group_id": groupID,
		"mapping_id":      mapping.ID,
		"issuer":          mapping.Issuer,
		"enabled":         mapping.Enabled == 1,
		"revoked_members": revoked,
	})
	RespondJSON(w, http.StatusOK, mapping)
}

// swagger:route DELETE /access-groups/{groupId}/oidc-mappings/{mappingId} access-groups deleteOIDCGroupMapping
//
// Delete an OIDC provider-group mapping and immediately remove its synchronized memberships.
// Requires a global administrator.
//
// Security:
//
//	bearer:
//
// Responses:
//
//	204: body:EmptyResponse
//	400: body:BadRequestError
//	401: body:UnauthorizedError
//	403: body:ForbiddenError
//	404: body:NotFoundError
//	500: body:ServerError
func (h *AccessGroupHandler) DeleteMapping(
	w http.ResponseWriter,
	r *http.Request,
) {
	groupID, ok := parseParamOrError(
		w,
		r,
		"groupId",
		invalidAccessGroupIDMessage,
	)
	if !ok {
		return
	}
	mappingID, ok := parseParamOrError(
		w,
		r,
		"mappingId",
		invalidMappingIDMessage,
	)
	if !ok {
		return
	}
	deleted, revoked, err := h.repo.DeleteOIDCAccessGroupMapping(
		r.Context(), groupID, mappingID,
	)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			RespondError(w, http.StatusNotFound, mappingNotFoundMessage)
			return
		}
		RespondError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if deleted == 0 {
		RespondError(w, http.StatusNotFound, mappingNotFoundMessage)
		return
	}
	audit.SetAccessGroupChange(r, map[string]any{
		"access_group_id": groupID,
		"mapping_id":      mappingID,
		"revoked_members": revoked,
	})
	w.WriteHeader(http.StatusNoContent)
}

// swagger:route GET /projects/{id}/access-groups access-groups listProjectAccessGroups
//
// List access groups assigned to a project.
//
// Produces:
// - application/json
// Security:
//
//	bearer:
//
// Responses:
//
//	200: body:ProjectAccessGroupListResponse
//	400: body:BadRequestError
//	401: body:UnauthorizedError
//	403: body:ForbiddenError
//	404: body:NotFoundError
//	500: body:ServerError
func (h *AccessGroupHandler) ListProjectGroups(
	w http.ResponseWriter,
	r *http.Request,
) {
	projectID, ok := requireExistingProject(w, r, h.repo)
	if !ok {
		return
	}
	groups, err := h.repo.Queries.ListProjectAccessGroups(
		r.Context(), projectID,
	)
	if err != nil {
		RespondError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if groups == nil {
		groups = []db.ListProjectAccessGroupsRow{}
	}
	RespondJSON(w, http.StatusOK, groups)
}

// swagger:route POST /projects/{id}/access-groups access-groups assignProjectAccessGroup
//
// Assign an access group to a project with a role ceiling.
// Requires global administrator or project administrator access.
//
// Consumes:
// - application/json
// Produces:
// - application/json
// Security:
//
//	bearer:
//
// Responses:
//
//	201: body:ProjectAccessGroupResponse
//	400: body:BadRequestError
//	401: body:UnauthorizedError
//	403: body:ForbiddenError
//	404: body:NotFoundError
//	409: body:ConflictError
//	422: body:ValidationError
//	500: body:ServerError
func (h *AccessGroupHandler) AssignProjectGroup(
	w http.ResponseWriter,
	r *http.Request,
) {
	projectID, ok := h.managedProjectID(w, r)
	if !ok {
		return
	}
	var req projectAccessGroupRequest
	if !readJSONBool(w, r, &req) {
		return
	}
	if req.AccessGroupID <= 0 || req.Role == "" {
		RespondError(
			w, http.StatusUnprocessableEntity,
			"access_group_id and role are required",
		)
		return
	}
	assignment, err := h.repo.AssignProjectAccessGroup(
		r.Context(), projectID, req.AccessGroupID, req.Role,
	)
	if err != nil {
		respondAccessGroupError(w, err)
		return
	}
	audit.SetAccessGroupChange(r, map[string]any{
		"project_id":      projectID,
		"access_group_id": req.AccessGroupID,
		"role":            assignment.Role,
	})
	RespondJSON(w, http.StatusCreated, assignment)
}

// swagger:route PUT /projects/{id}/access-groups/{groupId} access-groups updateProjectAccessGroup
//
// Update the role granted to an assigned access group on a project.
// Requires global administrator or project administrator access.
//
// Consumes:
// - application/json
// Produces:
// - application/json
// Security:
//
//	bearer:
//
// Responses:
//
//	200: body:ProjectAccessGroupResponse
//	400: body:BadRequestError
//	401: body:UnauthorizedError
//	403: body:ForbiddenError
//	404: body:NotFoundError
//	422: body:ValidationError
//	500: body:ServerError
func (h *AccessGroupHandler) UpdateProjectGroupRole(
	w http.ResponseWriter,
	r *http.Request,
) {
	projectID, ok := h.managedProjectID(w, r)
	if !ok {
		return
	}
	groupID, ok := parseParamOrError(
		w,
		r,
		"groupId",
		invalidAccessGroupIDMessage,
	)
	if !ok {
		return
	}
	var req projectAccessGroupRoleRequest
	if !readJSONBool(w, r, &req) {
		return
	}
	assignment, err := h.repo.UpdateProjectAccessGroupRole(
		r.Context(), projectID, groupID, req.Role,
	)
	if err != nil {
		respondAccessGroupError(w, err)
		return
	}
	audit.SetAccessGroupChange(r, map[string]any{
		"project_id":      projectID,
		"access_group_id": groupID,
		"role":            assignment.Role,
	})
	RespondJSON(w, http.StatusOK, assignment)
}

// swagger:route DELETE /projects/{id}/access-groups/{groupId} access-groups removeProjectAccessGroup
//
// Unassign an access group from a project.
// Requires global administrator or project administrator access.
//
// Security:
//
//	bearer:
//
// Responses:
//
//	204: body:EmptyResponse
//	400: body:BadRequestError
//	401: body:UnauthorizedError
//	403: body:ForbiddenError
//	404: body:NotFoundError
//	500: body:ServerError
func (h *AccessGroupHandler) RemoveProjectGroup(
	w http.ResponseWriter,
	r *http.Request,
) {
	projectID, ok := h.managedProjectID(w, r)
	if !ok {
		return
	}
	groupID, ok := parseParamOrError(
		w,
		r,
		"groupId",
		invalidAccessGroupIDMessage,
	)
	if !ok {
		return
	}
	deleted, err := h.repo.RemoveProjectAccessGroup(
		r.Context(), projectID, groupID,
	)
	if err != nil {
		RespondError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if deleted == 0 {
		RespondError(w, http.StatusNotFound, "Project access group not found")
		return
	}
	audit.SetAccessGroupChange(r, map[string]any{
		"project_id":      projectID,
		"access_group_id": groupID,
	})
	w.WriteHeader(http.StatusNoContent)
}

// swagger:route GET /projects/{id}/effective-members access-groups listEffectiveProjectMembers
//
// List effective project members and the direct, local-group, or OIDC-group sources
// contributing to each user's project role.
//
// Produces:
// - application/json
// Security:
//
//	bearer:
//
// Responses:
//
//	200: body:EffectiveProjectMemberListResponse
//	400: body:BadRequestError
//	401: body:UnauthorizedError
//	403: body:ForbiddenError
//	404: body:NotFoundError
//	500: body:ServerError
func (h *AccessGroupHandler) ListEffectiveMembers(
	w http.ResponseWriter,
	r *http.Request,
) {
	projectID, ok := requireExistingProject(w, r, h.repo)
	if !ok {
		return
	}
	members, err := h.repo.ListEffectiveProjectMembersWithSources(
		r.Context(), projectID,
	)
	if err != nil {
		RespondError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if members == nil {
		members = []repository.EffectiveProjectMemberView{}
	}
	RespondJSON(w, http.StatusOK, members)
}

func (h *AccessGroupHandler) managedProjectID(
	w http.ResponseWriter,
	r *http.Request,
) (int64, bool) {
	if auth.UserFromContext(r.Context()) == nil {
		RespondError(
			w, http.StatusUnauthorized, memberAuthenticationRequiredMessage,
		)
		return 0, false
	}
	projectID, ok := parseParamOrError(w, r, "id", invalidProjectIDMessage)
	if !ok {
		return 0, false
	}
	if !auth.CanManageProject(r.Context(), h.repo, projectID) {
		RespondError(w, http.StatusForbidden, memberAdminAccessRequiredMessage)
		return 0, false
	}
	return projectID, true
}

func parseParamOrError(
	w http.ResponseWriter,
	r *http.Request,
	name, message string,
) (int64, bool) {
	id, err := strconv.ParseInt(chi.URLParam(r, name), 10, 64)
	if err != nil || id <= 0 {
		RespondError(w, http.StatusBadRequest, message)
		return 0, false
	}
	return id, true
}

func respondAccessGroupError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, repository.ErrAccessGroupName),
		errors.Is(err, repository.ErrAccessGroupDescription),
		errors.Is(err, repository.ErrAccessGroupRole),
		errors.Is(err, repository.ErrOIDCGroupMappingInvalid):
		RespondError(w, http.StatusUnprocessableEntity, err.Error())
	case errors.Is(err, sql.ErrNoRows):
		RespondError(w, http.StatusNotFound, "Not found")
	case handler.IsUniqueViolation(err):
		RespondError(w, http.StatusConflict, "Record already exists")
	default:
		RespondError(w, http.StatusInternalServerError, err.Error())
	}
}
