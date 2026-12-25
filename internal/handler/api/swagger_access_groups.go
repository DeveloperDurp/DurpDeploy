package api

import (
	"durpdeploy/internal/db"
	"durpdeploy/internal/repository"
)

// swagger:model AccessGroupRequest
//
//nolint:unused // Used by Swagger specification generation.
type swaggerAccessGroupRequest struct {
	// required: true
	Name        string `json:"name"`
	Description string `json:"description"`
}

// swagger:model AccessGroupMemberRequest
//
//nolint:unused // Used by Swagger specification generation.
type swaggerAccessGroupMemberRequest struct {
	// required: true
	UserID int64 `json:"user_id"`
}

// swagger:model OIDCGroupMappingRequest
//
//nolint:unused // Used by Swagger specification generation.
type swaggerOIDCGroupMappingRequest struct {
	// required: true
	Issuer string `json:"issuer"`
	// required: true
	ProviderGroup string `json:"provider_group"`
	Enabled       *bool  `json:"enabled"`
}

// swagger:model ProjectAccessGroupRequest
//
//nolint:unused // Used by Swagger specification generation.
type swaggerProjectAccessGroupRequest struct {
	// required: true
	AccessGroupID int64 `json:"access_group_id"`
	// required: true
	Role string `json:"role"`
}

// swagger:model ProjectAccessGroupRoleRequest
//
//nolint:unused // Used by Swagger specification generation.
type swaggerProjectAccessGroupRoleRequest struct {
	// required: true
	Role string `json:"role"`
}

// swagger:model AccessGroupResponse
//
//nolint:unused // Used by Swagger specification generation.
type swaggerAccessGroupResponse struct {
	ID          int64  `json:"id"`
	Name        string `json:"name"`
	NameKey     string `json:"name_key"`
	Description string `json:"description"`
	CreatedAt   int64  `json:"created_at"`
}

// swagger:model AccessGroupMemberResponse
type swaggerAccessGroupMemberResponse struct {
	ID            int64  `json:"id"`
	AccessGroupID int64  `json:"access_group_id"`
	UserID        int64  `json:"user_id"`
	SourceKind    string `json:"source_kind"`
	OIDCMappingID *int64 `json:"oidc_mapping_id,omitempty"`
	CreatedAt     int64  `json:"created_at"`
}

type swaggerAccessGroupMemberListItem struct {
	ID                 int64   `json:"id"`
	AccessGroupID      int64   `json:"access_group_id"`
	UserID             int64   `json:"user_id"`
	SourceKind         string  `json:"source_kind"`
	OIDCMappingID      *int64  `json:"oidc_mapping_id,omitempty"`
	CreatedAt          int64   `json:"created_at"`
	UserName           string  `json:"user_name"`
	UserEmail          string  `json:"user_email"`
	UserGlobalRole     string  `json:"user_global_role"`
	OIDCIssuer         *string `json:"oidc_issuer,omitempty"`
	OIDCProviderGroup  *string `json:"oidc_provider_group,omitempty"`
	OIDCMappingEnabled *int64  `json:"oidc_mapping_enabled,omitempty"`
}

func toAccessGroupMemberResponse(
	m db.AccessGroupMember,
) swaggerAccessGroupMemberResponse {
	var mappingID *int64
	if m.OidcMappingID.Valid {
		v := m.OidcMappingID.Int64
		mappingID = &v
	}
	return swaggerAccessGroupMemberResponse{
		ID:            m.ID,
		AccessGroupID: m.AccessGroupID,
		UserID:        m.UserID,
		SourceKind:    m.SourceKind,
		OIDCMappingID: mappingID,
		CreatedAt:     m.CreatedAt,
	}
}

// swagger:model OIDCGroupMappingResponse
//
//nolint:unused // Used by Swagger specification generation.
type swaggerOIDCGroupMappingResponse struct {
	ID            int64  `json:"id"`
	AccessGroupID int64  `json:"access_group_id"`
	Issuer        string `json:"issuer"`
	ProviderGroup string `json:"provider_group"`
	Enabled       int64  `json:"enabled"`
	CreatedAt     int64  `json:"created_at"`
}

// swagger:model OIDCGroupMappingListResponse
//
//nolint:unused // Used by Swagger specification generation.
type swaggerOIDCGroupMappingListResponse []swaggerOIDCGroupMappingResponse

// swagger:model ProjectAccessGroupResponse
//
//nolint:unused // Used by Swagger specification generation.
type swaggerProjectAccessGroupResponse struct {
	ProjectID     int64  `json:"project_id"`
	AccessGroupID int64  `json:"access_group_id"`
	Role          string `json:"role"`
	CreatedAt     int64  `json:"created_at"`
}

// swagger:model ProjectAccessGroupListResponse
//
//nolint:unused // Used by Swagger specification generation.
type swaggerProjectAccessGroupListResponse []swaggerProjectAccessGroupResponse

// swagger:model EffectiveProjectMemberListResponse
//
//nolint:unused // Used by Swagger specification generation.
type swaggerEffectiveProjectMemberListResponse []repository.EffectiveProjectMemberView

// swagger:parameters listAccessGroups listAccessGroupMembers
//
//nolint:unused // Used by Swagger specification generation.
type listAccessGroupsParams struct {
	// in: query
	Limit int64 `json:"limit"`
	// in: query
	Offset int64 `json:"offset"`
}

// swagger:parameters getAccessGroup updateAccessGroup deleteAccessGroup listAccessGroupMembers addAccessGroupMember listOIDCGroupMappings createOIDCGroupMapping
//
//nolint:unused // Used by Swagger specification generation.
type accessGroupIDParam struct {
	// in: path
	// required: true
	GroupID int64 `json:"groupId"`
}

// swagger:parameters removeAccessGroupMember
//
//nolint:unused // Used by Swagger specification generation.
type accessGroupMemberIDParams struct {
	// in: path
	// required: true
	GroupID int64 `json:"groupId"`
	// in: path
	// required: true
	UserID int64 `json:"userId"`
}

// swagger:parameters updateOIDCGroupMapping deleteOIDCGroupMapping
//
//nolint:unused // Used by Swagger specification generation.
type accessGroupMappingIDParams struct {
	// in: path
	// required: true
	GroupID int64 `json:"groupId"`
	// in: path
	// required: true
	MappingID int64 `json:"mappingId"`
}

// swagger:parameters listProjectAccessGroups assignProjectAccessGroup listEffectiveProjectMembers
//
//nolint:unused // Used by Swagger specification generation.
type projectAccessGroupProjectParam struct {
	// in: path
	// required: true
	ID int64 `json:"id"`
}

// swagger:parameters updateProjectAccessGroup removeProjectAccessGroup
//
//nolint:unused // Used by Swagger specification generation.
type projectAccessGroupIDParams struct {
	// in: path
	// required: true
	ID int64 `json:"id"`
	// in: path
	// required: true
	GroupID int64 `json:"groupId"`
}

// swagger:parameters createAccessGroup updateAccessGroup
//
//nolint:unused // Used by Swagger specification generation.
type accessGroupBodyParam struct {
	// in: body
	// required: true
	Body swaggerAccessGroupRequest `json:"body"`
}

// swagger:parameters addAccessGroupMember
//
//nolint:unused // Used by Swagger specification generation.
type accessGroupMemberBodyParam struct {
	// in: body
	// required: true
	Body swaggerAccessGroupMemberRequest `json:"body"`
}

// swagger:parameters createOIDCGroupMapping updateOIDCGroupMapping
//
//nolint:unused // Used by Swagger specification generation.
type oidcGroupMappingBodyParam struct {
	// in: body
	// required: true
	Body swaggerOIDCGroupMappingRequest `json:"body"`
}

// swagger:parameters assignProjectAccessGroup
//
//nolint:unused // Used by Swagger specification generation.
type projectAccessGroupBodyParam struct {
	// in: body
	// required: true
	Body swaggerProjectAccessGroupRequest `json:"body"`
}

// swagger:parameters updateProjectAccessGroup
//
//nolint:unused // Used by Swagger specification generation.
type projectAccessGroupRoleBodyParam struct {
	// in: body
	// required: true
	Body swaggerProjectAccessGroupRoleRequest `json:"body"`
}
