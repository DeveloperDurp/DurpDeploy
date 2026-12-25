package repository

import (
	"context"
	"database/sql"
	"errors"
	"net/url"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/jackc/pgx/v5/pgconn"

	"durpdeploy/internal/db"
	"durpdeploy/internal/roles"
)

const (
	AccessGroupSourceLocal = "local"
	AccessGroupSourceOIDC  = "oidc"

	maxAccessGroupNameLen        = 100
	maxAccessGroupDescriptionLen = 500
	maxOIDCIssuerLen             = 512
	maxOIDCProviderGroupLen      = 255
)

var (
	ErrAccessGroupName = errors.New(
		"access group name must contain 1 to 100 characters without control characters",
	)
	ErrAccessGroupDescription = errors.New(
		"access group description must be at most 500 characters without control characters",
	)
	ErrAccessGroupRole = errors.New(
		"role must be viewer, deployer, maintainer, or admin",
	)
	ErrOIDCGroupMappingInvalid = errors.New(
		"issuer must be an http or https URL (max 512 characters) and provider_group must be 1 to 255 characters without control characters",
	)
	ErrOIDCGroupMappingStale = errors.New(
		"OIDC mapping changed; reload the page and try again",
	)
)

// EffectiveProjectMemberSource describes one active grant contributing to a
// user's effective project role.
type EffectiveProjectMemberSource struct {
	Kind          string `json:"kind"` // "direct", "local_group", or "oidc_group"
	Role          string `json:"role"`
	AccessGroupID int64  `json:"access_group_id,omitempty"`
	GroupName     string `json:"group_name,omitempty"`
	OIDCMappingID int64  `json:"oidc_mapping_id,omitempty"`
	Issuer        string `json:"issuer,omitempty"`
	ProviderGroup string `json:"provider_group,omitempty"`
}

// EffectiveProjectMemberView reports one user's resolved project role and all
// active grant sources for that project.
type EffectiveProjectMemberView struct {
	ProjectID   int64                          `json:"project_id"`
	UserID      int64                          `json:"user_id"`
	Name        string                         `json:"name"`
	Email       string                         `json:"email"`
	GlobalRole  string                         `json:"global_role"`
	ProjectRole string                         `json:"project_role"`
	Role        string                         `json:"role"`
	Sources     []EffectiveProjectMemberSource `json:"sources"`
}

// WithSerializableTx executes fn inside a serializable transaction and retries
// transient SQLite busy, PostgreSQL serialization, and SQL Server deadlock errors.
func (r *Repository) WithSerializableTx(
	ctx context.Context,
	fn func(*db.Queries) error,
) error {
	for attempt := 0; ; attempt++ {
		err := withSQLiteBusyRetry(ctx, func() error {
			tx, txErr := r.DB.BeginTx(ctx, &sql.TxOptions{
				Isolation: sql.LevelSerializable,
			})
			if txErr != nil {
				return txErr
			}
			defer tx.Rollback() //nolint:errcheck // Commit closes successful work.
			if fnErr := fn(r.Queries.WithTx(tx)); fnErr != nil {
				return fnErr
			}
			return tx.Commit()
		})
		if attempt >= 4 || !isSerializationConflict(err) {
			return err
		}
		if !waitForRetryBackoff(ctx, attempt) {
			return ctx.Err()
		}
	}
}

func isSerializationConflict(err error) bool {
	if err == nil {
		return false
	}
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && pgErr.Code == "40001" {
		return true
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "deadlock") ||
		strings.Contains(msg, "could not serialize") ||
		strings.Contains(msg, "sqlstate 40001")
}

func ValidateAccessGroupInput(
	name, description string,
) (cleanName, nameKey, cleanDesc string, err error) {
	cleanName = strings.TrimSpace(name)
	if !utf8.ValidString(cleanName) || cleanName == "" ||
		utf8.RuneCountInString(cleanName) > maxAccessGroupNameLen ||
		strings.ContainsFunc(cleanName, unicode.IsControl) {
		return "", "", "", ErrAccessGroupName
	}
	cleanDesc = strings.TrimSpace(description)
	if !utf8.ValidString(cleanDesc) ||
		utf8.RuneCountInString(cleanDesc) > maxAccessGroupDescriptionLen ||
		strings.ContainsFunc(cleanDesc, func(r rune) bool {
			return unicode.IsControl(r) && r != '\n' && r != '\r' && r != '\t'
		}) {
		return "", "", "", ErrAccessGroupDescription
	}
	return cleanName, strings.ToLower(cleanName), cleanDesc, nil
}

// ValidateOIDCGroupMappingInput validates issuer and exact provider group.
// provider_group is preserved verbatim so matching stays exact and case-sensitive.
func ValidateOIDCGroupMappingInput(
	issuer, providerGroup string,
) (string, string, error) {
	cleanIssuer := strings.TrimSpace(issuer)
	parsed, err := url.Parse(cleanIssuer)
	if err != nil || cleanIssuer == "" || len(cleanIssuer) > maxOIDCIssuerLen ||
		(parsed.Scheme != "http" && parsed.Scheme != "https") ||
		parsed.Host == "" || parsed.Fragment != "" ||
		strings.ContainsFunc(cleanIssuer, unicode.IsControl) ||
		strings.ContainsAny(cleanIssuer, " \t\r\n") {
		return "", "", ErrOIDCGroupMappingInvalid
	}
	if !utf8.ValidString(providerGroup) || providerGroup == "" ||
		len(providerGroup) > maxOIDCProviderGroupLen ||
		strings.ContainsFunc(providerGroup, unicode.IsControl) {
		return "", "", ErrOIDCGroupMappingInvalid
	}
	return cleanIssuer, providerGroup, nil
}

func (r *Repository) SaveAccessGroup(
	ctx context.Context,
	id int64,
	name, description string,
) (db.AccessGroup, error) {
	cleanName, nameKey, cleanDesc, err := ValidateAccessGroupInput(
		name, description,
	)
	if err != nil {
		return db.AccessGroup{}, err
	}
	if id == 0 {
		return r.Queries.CreateAccessGroup(ctx, db.CreateAccessGroupParams{
			Name:        cleanName,
			NameKey:     nameKey,
			Description: cleanDesc,
		})
	}
	return r.Queries.UpdateAccessGroup(ctx, db.UpdateAccessGroupParams{
		Name:        cleanName,
		NameKey:     nameKey,
		Description: cleanDesc,
		ID:          id,
	})
}

// DeleteAccessGroup removes member rows explicitly before the group and its
// mappings so SQLite, PostgreSQL, and SQL Server behave identically without
// multiple cascade paths.
func (r *Repository) DeleteAccessGroup(
	ctx context.Context,
	id int64,
) (int64, error) {
	var deleted int64
	err := withSQLiteBusyRetry(ctx, func() error {
		return r.WithTx(ctx, func(q *db.Queries) error {
			if err := q.DeleteAccessGroupMembersByGroup(ctx, id); err != nil {
				return err
			}
			if err := q.DeleteOIDCAccessGroupMappingsByGroup(ctx, id); err != nil {
				return err
			}
			var err error
			deleted, err = q.DeleteAccessGroup(ctx, id)
			return err
		})
	})
	return deleted, err
}

func (r *Repository) AddAccessGroupLocalMember(
	ctx context.Context,
	groupID, userID int64,
) (db.AccessGroupMember, error) {
	if _, err := r.Queries.GetAccessGroup(ctx, groupID); err != nil {
		return db.AccessGroupMember{}, err
	}
	if _, err := r.Queries.GetUserByID(ctx, userID); err != nil {
		return db.AccessGroupMember{}, err
	}
	return r.Queries.AddAccessGroupLocalMember(
		ctx,
		db.AddAccessGroupLocalMemberParams{
			AccessGroupID: groupID,
			UserID:        userID,
		},
	)
}

func (r *Repository) RemoveAccessGroupLocalMember(
	ctx context.Context,
	groupID, userID int64,
) (int64, error) {
	return r.Queries.RemoveAccessGroupLocalMember(
		ctx,
		db.RemoveAccessGroupLocalMemberParams{
			AccessGroupID: groupID,
			UserID:        userID,
		},
	)
}

func (r *Repository) CreateOIDCAccessGroupMapping(
	ctx context.Context,
	groupID int64,
	issuer, providerGroup string,
	enabled bool,
) (created db.OidcAccessGroupMapping, err error) {
	cleanIssuer, exactGroup, err := ValidateOIDCGroupMappingInput(
		issuer, providerGroup,
	)
	if err != nil {
		return db.OidcAccessGroupMapping{}, err
	}
	var enabledInt int64
	if enabled {
		enabledInt = 1
	}
	err = r.WithSerializableTx(ctx, func(q *db.Queries) error {
		if _, getErr := q.GetAccessGroup(ctx, groupID); getErr != nil {
			return getErr
		}
		var createErr error
		created, createErr = q.CreateOIDCAccessGroupMapping(
			ctx,
			db.CreateOIDCAccessGroupMappingParams{
				AccessGroupID: groupID,
				Issuer:        cleanIssuer,
				ProviderGroup: exactGroup,
				Enabled:       enabledInt,
			},
		)
		return createErr
	})
	return created, err
}

// UpdateOIDCAccessGroupMapping immediately removes synchronized OIDC members
// when a mapping is disabled or retargeted to a different issuer or group.
func (r *Repository) UpdateOIDCAccessGroupMapping(
	ctx context.Context,
	groupID, mappingID int64,
	issuer, providerGroup string,
	enabled bool,
) (updated db.OidcAccessGroupMapping, revokedMembers int64, err error) {
	cleanIssuer, exactGroup, err := ValidateOIDCGroupMappingInput(
		issuer, providerGroup,
	)
	if err != nil {
		return db.OidcAccessGroupMapping{}, 0, err
	}
	var enabledInt int64
	if enabled {
		enabledInt = 1
	}
	err = r.WithSerializableTx(ctx, func(q *db.Queries) error {
		revokedMembers = 0
		existing, getErr := q.GetOIDCAccessGroupMapping(
			ctx,
			db.GetOIDCAccessGroupMappingParams{
				AccessGroupID: groupID,
				ID:            mappingID,
			},
		)
		if getErr != nil {
			return getErr
		}
		clearMembers := existing.Issuer != cleanIssuer ||
			existing.ProviderGroup != exactGroup ||
			enabledInt == 0
		if clearMembers {
			revokedMembers, getErr = q.DeleteAccessGroupMembersByMapping(
				ctx,
				sql.NullInt64{Int64: mappingID, Valid: true},
			)
			if getErr != nil {
				return getErr
			}
		}
		updated, getErr = q.UpdateOIDCAccessGroupMapping(
			ctx,
			db.UpdateOIDCAccessGroupMappingParams{
				Issuer:        cleanIssuer,
				ProviderGroup: exactGroup,
				Enabled:       enabledInt,
				AccessGroupID: groupID,
				ID:            mappingID,
			},
		)
		return getErr
	})
	return updated, revokedMembers, err
}

// ToggleOIDCAccessGroupMapping changes only the enabled flag inside a
// serializable transaction and rejects stale issuer/provider_group targets so
// an outdated toggle form cannot undo a concurrent mapping retarget.
func (r *Repository) ToggleOIDCAccessGroupMapping(
	ctx context.Context,
	groupID, mappingID int64,
	expectedIssuer, expectedProviderGroup string,
	enabled bool,
) (updated db.OidcAccessGroupMapping, revokedMembers int64, err error) {
	var enabledInt int64
	if enabled {
		enabledInt = 1
	}
	err = r.WithSerializableTx(ctx, func(q *db.Queries) error {
		revokedMembers = 0
		existing, getErr := q.GetOIDCAccessGroupMapping(
			ctx,
			db.GetOIDCAccessGroupMappingParams{
				AccessGroupID: groupID,
				ID:            mappingID,
			},
		)
		if getErr != nil {
			return getErr
		}
		if expectedIssuer == "" || expectedProviderGroup == "" ||
			existing.Issuer != expectedIssuer ||
			existing.ProviderGroup != expectedProviderGroup {
			return ErrOIDCGroupMappingStale
		}
		if enabledInt == 0 {
			revokedMembers, getErr = q.DeleteAccessGroupMembersByMapping(
				ctx,
				sql.NullInt64{Int64: mappingID, Valid: true},
			)
			if getErr != nil {
				return getErr
			}
		}
		updated, getErr = q.UpdateOIDCAccessGroupMapping(
			ctx,
			db.UpdateOIDCAccessGroupMappingParams{
				Issuer:        existing.Issuer,
				ProviderGroup: existing.ProviderGroup,
				Enabled:       enabledInt,
				AccessGroupID: groupID,
				ID:            mappingID,
			},
		)
		return getErr
	})
	return updated, revokedMembers, err
}

func (r *Repository) DeleteOIDCAccessGroupMapping(
	ctx context.Context,
	groupID, mappingID int64,
) (deleted int64, revokedMembers int64, err error) {
	err = r.WithSerializableTx(ctx, func(q *db.Queries) error {
		deleted = 0
		revokedMembers = 0
		if _, getErr := q.GetOIDCAccessGroupMapping(
			ctx,
			db.GetOIDCAccessGroupMappingParams{
				AccessGroupID: groupID,
				ID:            mappingID,
			},
		); getErr != nil {
			return getErr
		}
		var delErr error
		revokedMembers, delErr = q.DeleteAccessGroupMembersByMapping(
			ctx,
			sql.NullInt64{Int64: mappingID, Valid: true},
		)
		if delErr != nil {
			return delErr
		}
		deleted, delErr = q.DeleteOIDCAccessGroupMapping(
			ctx,
			db.DeleteOIDCAccessGroupMappingParams{
				AccessGroupID: groupID,
				ID:            mappingID,
			},
		)
		return delErr
	})
	return deleted, revokedMembers, err
}

func (r *Repository) AssignProjectAccessGroup(
	ctx context.Context,
	projectID, groupID int64,
	role string,
) (db.ProjectAccessGroup, error) {
	if !roles.Valid(role) {
		return db.ProjectAccessGroup{}, ErrAccessGroupRole
	}
	if _, err := r.Queries.GetProject(ctx, projectID); err != nil {
		return db.ProjectAccessGroup{}, err
	}
	if _, err := r.Queries.GetAccessGroup(ctx, groupID); err != nil {
		return db.ProjectAccessGroup{}, err
	}
	return r.Queries.AssignProjectAccessGroup(
		ctx,
		db.AssignProjectAccessGroupParams{
			ProjectID:     projectID,
			AccessGroupID: groupID,
			Role:          role,
		},
	)
}

func (r *Repository) UpdateProjectAccessGroupRole(
	ctx context.Context,
	projectID, groupID int64,
	role string,
) (db.ProjectAccessGroup, error) {
	if !roles.Valid(role) {
		return db.ProjectAccessGroup{}, ErrAccessGroupRole
	}
	return r.Queries.UpdateProjectAccessGroupRole(
		ctx,
		db.UpdateProjectAccessGroupRoleParams{
			Role:          role,
			ProjectID:     projectID,
			AccessGroupID: groupID,
		},
	)
}

func (r *Repository) RemoveProjectAccessGroup(
	ctx context.Context,
	projectID, groupID int64,
) (int64, error) {
	return r.Queries.RemoveProjectAccessGroup(
		ctx,
		db.RemoveProjectAccessGroupParams{
			ProjectID:     projectID,
			AccessGroupID: groupID,
		},
	)
}

func resolveEffectiveRole(globalRole, projectRole string) string {
	if globalRole == "admin" {
		return "admin"
	}
	if roles.Rank(globalRole) < roles.Rank(projectRole) {
		return globalRole
	}
	return projectRole
}

func (r *Repository) ListEffectiveProjectMembersWithSources(
	ctx context.Context,
	projectID int64,
) ([]EffectiveProjectMemberView, error) {
	var effective []db.ListEffectiveProjectMembersRow
	var direct []db.ListProjectDirectGrantSourcesRow
	var groupGrants []db.ListProjectGroupGrantSourcesRow
	err := r.WithSerializableTx(ctx, func(q *db.Queries) error {
		var qErr error
		effective, qErr = q.ListEffectiveProjectMembers(ctx, projectID)
		if qErr != nil {
			return qErr
		}
		direct, qErr = q.ListProjectDirectGrantSources(ctx, projectID)
		if qErr != nil {
			return qErr
		}
		groupGrants, qErr = q.ListProjectGroupGrantSources(ctx, projectID)
		return qErr
	})
	if err != nil {
		return nil, err
	}

	sourcesByUser := make(
		map[int64][]EffectiveProjectMemberSource,
		len(effective),
	)
	for _, d := range direct {
		sourcesByUser[d.UserID] = append(
			sourcesByUser[d.UserID],
			EffectiveProjectMemberSource{
				Kind: "direct",
				Role: d.Role,
			},
		)
	}
	for _, g := range groupGrants {
		src := EffectiveProjectMemberSource{
			Kind:          "local_group",
			Role:          g.Role,
			AccessGroupID: g.AccessGroupID,
			GroupName:     g.GroupName,
		}
		if g.SourceKind == AccessGroupSourceOIDC {
			src.Kind = "oidc_group"
			if g.OidcMappingID.Valid {
				src.OIDCMappingID = g.OidcMappingID.Int64
			}
			if g.OidcIssuer.Valid {
				src.Issuer = g.OidcIssuer.String
			}
			if g.OidcProviderGroup.Valid {
				src.ProviderGroup = g.OidcProviderGroup.String
			}
		}
		sourcesByUser[g.UserID] = append(sourcesByUser[g.UserID], src)
	}

	result := make([]EffectiveProjectMemberView, len(effective))
	for i, row := range effective {
		result[i] = EffectiveProjectMemberView{
			ProjectID:   row.ProjectID,
			UserID:      row.UserID,
			Name:        row.UserName,
			Email:       row.UserEmail,
			GlobalRole:  row.UserGlobalRole,
			ProjectRole: row.Role,
			Role:        resolveEffectiveRole(row.UserGlobalRole, row.Role),
			Sources:     sourcesByUser[row.UserID],
		}
	}
	return result, nil
}
