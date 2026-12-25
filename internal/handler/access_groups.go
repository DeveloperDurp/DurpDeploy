package handler

import (
	"database/sql"
	"errors"
	"fmt"
	"net/http"
	"strconv"

	"github.com/a-h/templ"
	"github.com/go-chi/chi/v5"

	"durpdeploy/internal/audit"
	"durpdeploy/internal/auth"
	"durpdeploy/internal/db"
	"durpdeploy/internal/repository"
	"durpdeploy/views/pages"
)

const (
	adminAccessGroupsPath       = "/admin/access-groups"
	invalidAccessGroupIDMessage = "Invalid access group ID"
	invalidMappingIDMessage     = "Invalid mapping ID"
	accessGroupNotFoundMessage  = "Access group not found"
)

// AccessGroupsHandler manages global access groups, local memberships,
// OIDC provider-group mappings, and per-project group assignments.
type AccessGroupsHandler struct {
	repo *repository.Repository
}

func NewAccessGroupsHandler(
	repo *repository.Repository,
) *AccessGroupsHandler {
	return &AccessGroupsHandler{repo: repo}
}

func (h *ProjectHandler) loadProjectAccessGroupsComponent(
	r *http.Request,
	projectID int64,
	oob ...bool,
) templ.Component {
	canManage := auth.CanManageProject(r.Context(), h.repo, projectID)
	assigned, err := h.repo.Queries.ListProjectAccessGroups(
		r.Context(), projectID,
	)
	if err != nil {
		return nil
	}
	effective, err := h.repo.ListEffectiveProjectMembersWithSources(
		r.Context(), projectID,
	)
	if err != nil {
		return nil
	}
	var available []db.ListAccessGroupOptionsRow
	if canManage {
		all, err := h.repo.Queries.ListAccessGroupOptions(r.Context())
		if err == nil {
			taken := make(map[int64]bool, len(assigned))
			for _, g := range assigned {
				taken[g.AccessGroupID] = true
			}
			for _, g := range all {
				if !taken[g.ID] {
					available = append(available, g)
				}
			}
		}
	}
	return pages.ProjectAccessOverview(
		projectID, assigned, available, effective, canManage, "", oob...,
	)
}

func (h *AccessGroupsHandler) ListGroups(
	w http.ResponseWriter,
	r *http.Request,
) {
	groups, err := h.repo.Queries.ListAccessGroups(r.Context())
	if err != nil {
		http.Error(
			w,
			"Could not list access groups",
			http.StatusInternalServerError,
		)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	_ = pages.AccessGroupsPage(groups, "", r.URL.Path).Render(r.Context(), w)
}

func (h *AccessGroupsHandler) CreateGroup(
	w http.ResponseWriter,
	r *http.Request,
) {
	if err := r.ParseForm(); err != nil {
		http.Error(w, "Invalid form", http.StatusBadRequest)
		return
	}
	group, err := h.repo.SaveAccessGroup(
		r.Context(), 0, r.FormValue("name"), r.FormValue("description"),
	)
	if err != nil {
		groups, _ := h.repo.Queries.ListAccessGroups(r.Context())
		status := accessGroupErrorStatus(err)
		w.WriteHeader(status)
		_ = pages.AccessGroupsPage(groups, accessGroupErrorMessage(err), adminAccessGroupsPath).
			Render(r.Context(), w)
		return
	}
	audit.SetAccessGroupChange(r, map[string]any{
		"access_group_id": group.ID,
		"name":            group.Name,
	})
	http.Redirect(
		w, r, fmt.Sprintf("%s/%d", adminAccessGroupsPath, group.ID),
		http.StatusSeeOther,
	)
}

func (h *AccessGroupsHandler) Detail(
	w http.ResponseWriter,
	r *http.Request,
) {
	groupID, ok := parseAccessGroupRouteID(
		w,
		r,
		"groupId",
		invalidAccessGroupIDMessage,
	)
	if !ok {
		return
	}
	h.renderGroupDetail(w, r, groupID, "", "", http.StatusOK)
}

func (h *AccessGroupsHandler) renderGroupDetail(
	w http.ResponseWriter,
	r *http.Request,
	groupID int64,
	errorMsg, successMsg string,
	status int,
) {
	group, err := h.repo.Queries.GetAccessGroup(r.Context(), groupID)
	if errors.Is(err, sql.ErrNoRows) {
		http.Error(w, accessGroupNotFoundMessage, http.StatusNotFound)
		return
	}
	if err != nil {
		http.Error(
			w,
			"Could not load access group",
			http.StatusInternalServerError,
		)
		return
	}
	members, err := h.repo.Queries.ListAccessGroupMembers(r.Context(), groupID)
	if err != nil {
		http.Error(
			w,
			"Could not load group members",
			http.StatusInternalServerError,
		)
		return
	}
	allUsers, err := h.repo.Queries.ListUsers(r.Context())
	if err != nil {
		http.Error(w, "Could not load users", http.StatusInternalServerError)
		return
	}
	localMemberIDs := make(map[int64]bool)
	for _, m := range members {
		if m.SourceKind == repository.AccessGroupSourceLocal {
			localMemberIDs[m.UserID] = true
		}
	}
	var availableUsers []db.ListUsersRow
	for _, u := range allUsers {
		if !localMemberIDs[u.ID] {
			availableUsers = append(availableUsers, u)
		}
	}
	mappings, err := h.repo.Queries.ListOIDCAccessGroupMappings(
		r.Context(), groupID,
	)
	if err != nil {
		http.Error(
			w,
			"Could not load OIDC mappings",
			http.StatusInternalServerError,
		)
		return
	}
	projects, err := h.repo.Queries.ListProjectsForAccessGroup(
		r.Context(), groupID,
	)
	if err != nil {
		http.Error(
			w,
			"Could not load assigned projects",
			http.StatusInternalServerError,
		)
		return
	}
	defaultIssuer, _ := h.repo.StartupLookup("DURPDEPLOY_OIDC_ISSUER")
	w.Header().Set("Cache-Control", "no-store")
	if status != http.StatusOK {
		w.WriteHeader(status)
	}
	_ = pages.AccessGroupDetailPage(
		group,
		members,
		availableUsers,
		mappings,
		projects,
		defaultIssuer,
		errorMsg,
		successMsg,
		fmt.Sprintf("%s/%d", adminAccessGroupsPath, groupID),
	).Render(r.Context(), w)
}

func (h *AccessGroupsHandler) UpdateGroup(
	w http.ResponseWriter,
	r *http.Request,
) {
	groupID, ok := parseAccessGroupRouteID(
		w,
		r,
		"groupId",
		invalidAccessGroupIDMessage,
	)
	if !ok {
		return
	}
	if err := r.ParseForm(); err != nil {
		http.Error(w, "Invalid form", http.StatusBadRequest)
		return
	}
	group, err := h.repo.SaveAccessGroup(
		r.Context(), groupID, r.FormValue("name"), r.FormValue("description"),
	)
	if err != nil {
		h.renderGroupDetail(
			w, r, groupID, accessGroupErrorMessage(err), "",
			accessGroupErrorStatus(err),
		)
		return
	}
	audit.SetAccessGroupChange(r, map[string]any{
		"access_group_id": group.ID,
		"name":            group.Name,
	})
	h.redirectGroupDetail(w, r, groupID)
}

func (h *AccessGroupsHandler) DeleteGroup(
	w http.ResponseWriter,
	r *http.Request,
) {
	groupID, ok := parseAccessGroupRouteID(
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
		http.Error(
			w,
			"Could not delete access group",
			http.StatusInternalServerError,
		)
		return
	}
	if deleted == 0 {
		http.Error(w, accessGroupNotFoundMessage, http.StatusNotFound)
		return
	}
	audit.SetAccessGroupChange(r, map[string]any{
		"access_group_id": groupID,
	})
	if isFragmentRequest(r) {
		w.Header().Set(hxRedirectHeader, adminAccessGroupsPath)
		w.WriteHeader(http.StatusOK)
		return
	}
	http.Redirect(w, r, adminAccessGroupsPath, http.StatusSeeOther)
}

func (h *AccessGroupsHandler) AddMember(
	w http.ResponseWriter,
	r *http.Request,
) {
	groupID, ok := parseAccessGroupRouteID(
		w,
		r,
		"groupId",
		invalidAccessGroupIDMessage,
	)
	if !ok {
		return
	}
	if err := r.ParseForm(); err != nil {
		http.Error(w, "Invalid form", http.StatusBadRequest)
		return
	}
	userID, err := strconv.ParseInt(r.FormValue("user_id"), 10, 64)
	if err != nil || userID <= 0 {
		h.renderGroupDetail(
			w, r, groupID, invalidMemberUserID, "",
			http.StatusUnprocessableEntity,
		)
		return
	}
	if _, err := h.repo.AddAccessGroupLocalMember(
		r.Context(), groupID, userID,
	); err != nil {
		h.renderGroupDetail(
			w, r, groupID, accessGroupErrorMessage(err), "",
			accessGroupErrorStatus(err),
		)
		return
	}
	audit.SetAccessGroupChange(r, map[string]any{
		"access_group_id": groupID,
		"user_id":         userID,
		"source_kind":     repository.AccessGroupSourceLocal,
	})
	h.redirectGroupDetail(w, r, groupID)
}

func (h *AccessGroupsHandler) RemoveMember(
	w http.ResponseWriter,
	r *http.Request,
) {
	groupID, ok := parseAccessGroupRouteID(
		w,
		r,
		"groupId",
		invalidAccessGroupIDMessage,
	)
	if !ok {
		return
	}
	userID, ok := parseAccessGroupRouteID(w, r, "userId", invalidMemberUserID)
	if !ok {
		return
	}
	deleted, err := h.repo.RemoveAccessGroupLocalMember(
		r.Context(), groupID, userID,
	)
	if err != nil {
		http.Error(w, "Could not remove member", http.StatusInternalServerError)
		return
	}
	if deleted == 0 {
		http.Error(w, "Local group member not found", http.StatusNotFound)
		return
	}
	audit.SetAccessGroupChange(r, map[string]any{
		"access_group_id": groupID,
		"user_id":         userID,
		"source_kind":     repository.AccessGroupSourceLocal,
	})
	h.redirectGroupDetail(w, r, groupID)
}

func (h *AccessGroupsHandler) CreateMapping(
	w http.ResponseWriter,
	r *http.Request,
) {
	groupID, ok := parseAccessGroupRouteID(
		w,
		r,
		"groupId",
		invalidAccessGroupIDMessage,
	)
	if !ok {
		return
	}
	if err := r.ParseForm(); err != nil {
		http.Error(w, "Invalid form", http.StatusBadRequest)
		return
	}
	enabled := r.FormValue("enabled") != "0" &&
		r.FormValue("enabled") != "false"
	mapping, err := h.repo.CreateOIDCAccessGroupMapping(
		r.Context(),
		groupID,
		r.FormValue("issuer"),
		r.FormValue("provider_group"),
		enabled,
	)
	if err != nil {
		h.renderGroupDetail(
			w, r, groupID, accessGroupErrorMessage(err), "",
			accessGroupErrorStatus(err),
		)
		return
	}
	audit.SetAccessGroupChange(r, map[string]any{
		"access_group_id": groupID,
		"mapping_id":      mapping.ID,
		"issuer":          mapping.Issuer,
		"enabled":         mapping.Enabled == 1,
	})
	h.redirectGroupDetail(w, r, groupID)
}

func (h *AccessGroupsHandler) UpdateMapping(
	w http.ResponseWriter,
	r *http.Request,
) {
	groupID, ok := parseAccessGroupRouteID(
		w,
		r,
		"groupId",
		invalidAccessGroupIDMessage,
	)
	if !ok {
		return
	}
	mappingID, ok := parseAccessGroupRouteID(
		w,
		r,
		"mappingId",
		invalidMappingIDMessage,
	)
	if !ok {
		return
	}
	if err := r.ParseForm(); err != nil {
		http.Error(w, "Invalid form", http.StatusBadRequest)
		return
	}
	enabled := r.FormValue("enabled") == "1" ||
		r.FormValue("enabled") == "true" ||
		r.FormValue("enabled") == "on"
	mapping, revoked, err := h.repo.ToggleOIDCAccessGroupMapping(
		r.Context(),
		groupID,
		mappingID,
		r.FormValue("issuer"),
		r.FormValue("provider_group"),
		enabled,
	)
	if err != nil {
		h.renderGroupDetail(
			w, r, groupID, accessGroupErrorMessage(err), "",
			accessGroupErrorStatus(err),
		)
		return
	}
	audit.SetAccessGroupChange(r, map[string]any{
		"access_group_id": groupID,
		"mapping_id":      mapping.ID,
		"issuer":          mapping.Issuer,
		"enabled":         mapping.Enabled == 1,
		"revoked_members": revoked,
	})
	h.redirectGroupDetail(w, r, groupID)
}

func (h *AccessGroupsHandler) DeleteMapping(
	w http.ResponseWriter,
	r *http.Request,
) {
	groupID, ok := parseAccessGroupRouteID(
		w,
		r,
		"groupId",
		invalidAccessGroupIDMessage,
	)
	if !ok {
		return
	}
	mappingID, ok := parseAccessGroupRouteID(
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
			http.Error(w, "OIDC mapping not found", http.StatusNotFound)
			return
		}
		http.Error(
			w,
			"Could not delete mapping",
			http.StatusInternalServerError,
		)
		return
	}
	if deleted == 0 {
		http.Error(w, "OIDC mapping not found", http.StatusNotFound)
		return
	}
	audit.SetAccessGroupChange(r, map[string]any{
		"access_group_id": groupID,
		"mapping_id":      mappingID,
		"revoked_members": revoked,
	})
	h.redirectGroupDetail(w, r, groupID)
}

func (h *AccessGroupsHandler) AssignProjectGroup(
	w http.ResponseWriter,
	r *http.Request,
) {
	projectID, err := parseProjectID(r)
	if err != nil {
		http.Error(w, invalidProjectIDMessage, http.StatusBadRequest)
		return
	}
	if !auth.CanManageProject(r.Context(), h.repo, projectID) {
		auth.RenderUnauthorized(w, r)
		return
	}
	if err := r.ParseForm(); err != nil {
		http.Error(w, "Invalid form", http.StatusBadRequest)
		return
	}
	groupID, err := strconv.ParseInt(r.FormValue("access_group_id"), 10, 64)
	if err != nil || groupID <= 0 {
		SetToastError(w, invalidAccessGroupIDMessage)
		http.Error(
			w,
			invalidAccessGroupIDMessage,
			http.StatusUnprocessableEntity,
		)
		return
	}
	assignment, err := h.repo.AssignProjectAccessGroup(
		r.Context(), projectID, groupID, r.FormValue("role"),
	)
	if err != nil {
		SetToastError(w, accessGroupErrorMessage(err))
		http.Error(w, accessGroupErrorMessage(err), accessGroupErrorStatus(err))
		return
	}
	audit.SetAccessGroupChange(r, map[string]any{
		"project_id":      projectID,
		"access_group_id": groupID,
		"role":            assignment.Role,
	})
	navigateProjectPage(
		w,
		r,
		fmt.Sprintf("/projects/%d/edit", projectID),
		false,
	)
}

func (h *AccessGroupsHandler) UpdateProjectGroupRole(
	w http.ResponseWriter,
	r *http.Request,
) {
	projectID, err := parseProjectID(r)
	if err != nil {
		http.Error(w, invalidProjectIDMessage, http.StatusBadRequest)
		return
	}
	if !auth.CanManageProject(r.Context(), h.repo, projectID) {
		auth.RenderUnauthorized(w, r)
		return
	}
	groupID, ok := parseAccessGroupRouteID(
		w,
		r,
		"groupId",
		invalidAccessGroupIDMessage,
	)
	if !ok {
		return
	}
	if err := r.ParseForm(); err != nil {
		http.Error(w, "Invalid form", http.StatusBadRequest)
		return
	}
	assignment, err := h.repo.UpdateProjectAccessGroupRole(
		r.Context(), projectID, groupID, r.FormValue("role"),
	)
	if err != nil {
		SetToastError(w, accessGroupErrorMessage(err))
		http.Error(w, accessGroupErrorMessage(err), accessGroupErrorStatus(err))
		return
	}
	audit.SetAccessGroupChange(r, map[string]any{
		"project_id":      projectID,
		"access_group_id": groupID,
		"role":            assignment.Role,
	})
	navigateProjectPage(
		w,
		r,
		fmt.Sprintf("/projects/%d/edit", projectID),
		false,
	)
}

func (h *AccessGroupsHandler) RemoveProjectGroup(
	w http.ResponseWriter,
	r *http.Request,
) {
	projectID, err := parseProjectID(r)
	if err != nil {
		http.Error(w, invalidProjectIDMessage, http.StatusBadRequest)
		return
	}
	if !auth.CanManageProject(r.Context(), h.repo, projectID) {
		auth.RenderUnauthorized(w, r)
		return
	}
	groupID, ok := parseAccessGroupRouteID(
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
		http.Error(
			w,
			"Could not remove group assignment",
			http.StatusInternalServerError,
		)
		return
	}
	if deleted == 0 {
		http.Error(w, "Project access group not found", http.StatusNotFound)
		return
	}
	audit.SetAccessGroupChange(r, map[string]any{
		"project_id":      projectID,
		"access_group_id": groupID,
	})
	navigateProjectPage(
		w,
		r,
		fmt.Sprintf("/projects/%d/edit", projectID),
		false,
	)
}

func (h *AccessGroupsHandler) redirectGroupDetail(
	w http.ResponseWriter,
	r *http.Request,
	groupID int64,
) {
	target := fmt.Sprintf("%s/%d", adminAccessGroupsPath, groupID)
	if isFragmentRequest(r) {
		w.Header().Set(hxRedirectHeader, target)
		w.WriteHeader(http.StatusOK)
		return
	}
	http.Redirect(w, r, target, http.StatusSeeOther)
}

func parseAccessGroupRouteID(
	w http.ResponseWriter,
	r *http.Request,
	param, message string,
) (int64, bool) {
	id, err := strconv.ParseInt(chi.URLParam(r, param), 10, 64)
	if err != nil || id <= 0 {
		http.Error(w, message, http.StatusBadRequest)
		return 0, false
	}
	return id, true
}

func accessGroupErrorStatus(err error) int {
	switch {
	case errors.Is(err, repository.ErrAccessGroupName),
		errors.Is(err, repository.ErrAccessGroupDescription),
		errors.Is(err, repository.ErrAccessGroupRole),
		errors.Is(err, repository.ErrOIDCGroupMappingInvalid):
		return http.StatusUnprocessableEntity
	case errors.Is(err, sql.ErrNoRows):
		return http.StatusNotFound
	case errors.Is(err, repository.ErrOIDCGroupMappingStale),
		IsUniqueViolation(err):
		return http.StatusConflict
	default:
		return http.StatusInternalServerError
	}
}

func accessGroupErrorMessage(err error) string {
	switch {
	case errors.Is(err, repository.ErrAccessGroupName),
		errors.Is(err, repository.ErrAccessGroupDescription),
		errors.Is(err, repository.ErrAccessGroupRole),
		errors.Is(err, repository.ErrOIDCGroupMappingInvalid):
		return err.Error()
	case errors.Is(err, sql.ErrNoRows):
		return "Record not found"
	case errors.Is(err, repository.ErrOIDCGroupMappingStale):
		return err.Error()
	case IsUniqueViolation(err):
		return "A record with those details already exists"
	default:
		return "Could not save access group change"
	}
}
