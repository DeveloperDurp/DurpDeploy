package repository

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"slices"
	"time"

	"durpdeploy/internal/db"
	"durpdeploy/internal/roles"
)

const (
	TokenScopeGlobal  = "global"
	TokenScopeScoped  = "scoped"
	TokenScopeExecute = "execute"

	ExecuteCoverageGlobal = "global"
	ExecuteCoverageScoped = "scoped"
	ExecuteCoveragePinned = "pinned"
)

// TokenRunbookGrant pins an execute token to one immutable runbook version
// in a specific project and environment.
type TokenRunbookGrant struct {
	ProjectID     int64  `json:"project_id"`
	EnvironmentID int64  `json:"environment_id"`
	RunbookID     int64  `json:"runbook_id"`
	VersionID     int64  `json:"version_id"`
	VersionDigest string `json:"version_digest,omitempty"`
}

// TokenExecutePolicy describes execute-only API token coverage and targets.
type TokenExecutePolicy struct {
	Coverage      string              `json:"coverage"`
	AllowProjects bool                `json:"allow_projects"`
	AllowRunbooks bool                `json:"allow_runbooks"`
	RunbookGrants []TokenRunbookGrant `json:"runbook_grants,omitempty"`
}

// TokenInvocation identifies the API token and owner initiating an execution.
type TokenInvocation struct {
	TokenID string
	UserID  int64
	Scope   string
}

var (
	ErrTokenExpiryRequired = errors.New(
		"execute tokens require a future expiration time",
	)
	ErrTokenExpiryPast = errors.New(
		"expiration time must be in the future",
	)
	ErrTokenExecuteTargetRequired = errors.New(
		"select at least one execution target",
	)
	ErrTokenRunbookGrantsRequired = errors.New(
		"select at least one pinned runbook version grant",
	)
	ErrTokenExecutionDenied = errors.New(
		"token is not authorized for this execution",
	)
	ErrTokenVersionDigestMismatch = errors.New(
		"runbook version digest no longer matches token grant",
	)
)

// EffectiveProjectRole intersects a user's global role with their project
// membership role. Global admins bypass project membership.
func EffectiveProjectRole(
	ctx context.Context,
	q *db.Queries,
	user db.User,
	projectID int64,
) (string, bool, error) {
	if user.Role == "admin" {
		return "admin", true, nil
	}
	member, err := q.GetEffectiveProjectMember(
		ctx,
		db.GetEffectiveProjectMemberParams{
			ProjectID: projectID,
			UserID:    user.ID,
		},
	)
	if errors.Is(err, sql.ErrNoRows) {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	effective := user.Role
	if roles.Rank(member.Role) < roles.Rank(effective) {
		effective = member.Role
	}
	return effective, true, nil
}

// ComputeRunbookVersionDigest returns the canonical SHA-256 hex digest of an
// immutable runbook version's script, step configuration, and artifact pin.
// Credential secret rotation updates release_variables and preserves this hash.
func ComputeRunbookVersionDigest(
	ctx context.Context,
	q *db.Queries,
	version db.RunbookVersion,
	release db.Release,
) (string, error) {
	type artifactPin struct {
		RepositoryID int64  `json:"repository_id"`
		URL          string `json:"url"`
		Version      string `json:"version"`
		SHA256       string `json:"sha256"`
		Size         int64  `json:"size"`
	}
	var pin *artifactPin
	if art, err := q.GetReleaseArtifact(ctx, release.ID); err == nil {
		pin = &artifactPin{
			RepositoryID: art.RepositoryID,
			URL:          art.Url,
			Version:      art.Version,
			SHA256:       art.Sha256,
			Size:         art.Size,
		}
	} else if !errors.Is(err, sql.ErrNoRows) {
		return "", err
	}
	payload := struct {
		VersionID int64        `json:"version_id"`
		RunbookID int64        `json:"runbook_id"`
		Version   int64        `json:"version"`
		ReleaseID int64        `json:"release_id"`
		ProjectID int64        `json:"project_id"`
		StepsJSON string       `json:"steps_json"`
		Artifact  *artifactPin `json:"artifact,omitempty"`
	}{
		VersionID: version.ID,
		RunbookID: version.RunbookID,
		Version:   version.Version,
		ReleaseID: version.ReleaseID,
		ProjectID: release.ProjectID,
		StepsJSON: release.StepsJson,
		Artifact:  pin,
	}
	encoded, err := json.Marshal(payload)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(encoded)
	return hex.EncodeToString(sum[:]), nil
}

func (r *Repository) validateExecuteScope(
	ctx context.Context,
	user db.User,
	grant TokenScope,
	now int64,
) (TokenScope, error) {
	if grant.Role != "" || grant.Execute == nil {
		return grant, ErrTokenScope
	}
	if grant.ClearExpiresAt {
		return grant, errors.Join(ErrTokenScope, ErrTokenExpiryRequired)
	}
	if grant.ExpiresAt == nil {
		if !grant.PreserveExpiresAt {
			return grant, errors.Join(ErrTokenScope, ErrTokenExpiryRequired)
		}
	} else if *grant.ExpiresAt <= now {
		return grant, errors.Join(ErrTokenScope, ErrTokenExpiryRequired)
	}
	policy := TokenExecutePolicy{
		Coverage:      grant.Execute.Coverage,
		AllowProjects: grant.Execute.AllowProjects,
		AllowRunbooks: grant.Execute.AllowRunbooks,
	}
	switch policy.Coverage {
	case ExecuteCoverageGlobal:
		if len(grant.ProjectIDs) != 0 || len(grant.Execute.RunbookGrants) != 0 {
			return grant, ErrTokenScope
		}
		if !policy.AllowProjects && !policy.AllowRunbooks {
			return grant, errors.Join(
				ErrTokenScope, ErrTokenExecuteTargetRequired,
			)
		}
		if err := validateGlobalExecuteAuthority(user, policy); err != nil {
			return grant, err
		}
		grant.ProjectIDs = []int64{}
		grant.Execute = &policy
		return grant, nil

	case ExecuteCoverageScoped:
		if len(grant.Execute.RunbookGrants) != 0 {
			return grant, ErrTokenScope
		}
		if !policy.AllowProjects && !policy.AllowRunbooks {
			return grant, errors.Join(
				ErrTokenScope, ErrTokenExecuteTargetRequired,
			)
		}
		if len(grant.ProjectIDs) == 0 {
			return grant, errors.Join(ErrTokenScope, ErrTokenProjectsRequired)
		}
		grant.ProjectIDs = slices.Clone(grant.ProjectIDs)
		slices.Sort(grant.ProjectIDs)
		grant.ProjectIDs = slices.Compact(grant.ProjectIDs)
		if err := r.validateScopedExecuteProjects(
			ctx, user, grant.ProjectIDs, policy,
		); err != nil {
			return grant, err
		}
		grant.Execute = &policy
		return grant, nil

	case ExecuteCoveragePinned:
		if len(grant.ProjectIDs) != 0 || policy.AllowProjects {
			return grant, ErrTokenScope
		}
		if len(grant.Execute.RunbookGrants) == 0 {
			return grant, errors.Join(
				ErrTokenScope, ErrTokenRunbookGrantsRequired,
			)
		}
		policy.AllowRunbooks = true
		normalized, err := r.validatePinnedRunbookGrants(
			ctx, user, grant.Execute.RunbookGrants,
		)
		if err != nil {
			return grant, err
		}
		policy.RunbookGrants = normalized
		grant.ProjectIDs = []int64{}
		grant.Execute = &policy
		return grant, nil

	default:
		return grant, ErrTokenScope
	}
}

func validateGlobalExecuteAuthority(
	user db.User, policy TokenExecutePolicy,
) error {
	if policy.AllowProjects && !roles.AtLeast(user.Role, "deployer") {
		return ErrTokenRoleCeiling
	}
	if policy.AllowRunbooks && !roles.AtLeast(user.Role, "maintainer") {
		return ErrTokenRoleCeiling
	}
	return nil
}

func (r *Repository) validateScopedExecuteProjects(
	ctx context.Context,
	user db.User,
	projectIDs []int64,
	policy TokenExecutePolicy,
) error {
	for _, projectID := range projectIDs {
		if projectID <= 0 {
			return ErrTokenScope
		}
		if _, err := r.Queries.GetProject(ctx, projectID); err != nil {
			return ErrTokenScope
		}
		effective, member, err := EffectiveProjectRole(
			ctx, r.Queries, user, projectID,
		)
		if err != nil || !member {
			return ErrTokenScope
		}
		if policy.AllowProjects && !roles.AtLeast(effective, "deployer") {
			return ErrTokenRoleCeiling
		}
		if policy.AllowRunbooks && !roles.AtLeast(effective, "maintainer") {
			return ErrTokenRoleCeiling
		}
	}
	return nil
}

func (r *Repository) validatePinnedRunbookGrants(
	ctx context.Context,
	user db.User,
	grants []TokenRunbookGrant,
) ([]TokenRunbookGrant, error) {
	type grantKey struct {
		projectID, environmentID, runbookID, versionID int64
	}
	seen := make(map[grantKey]struct{}, len(grants))
	result := make([]TokenRunbookGrant, 0, len(grants))
	for _, item := range grants {
		if item.ProjectID <= 0 || item.EnvironmentID <= 0 ||
			item.RunbookID <= 0 || item.VersionID <= 0 {
			return nil, ErrTokenScope
		}
		key := grantKey{
			item.ProjectID, item.EnvironmentID, item.RunbookID, item.VersionID,
		}
		if _, dup := seen[key]; dup {
			return nil, ErrTokenScope
		}
		seen[key] = struct{}{}

		project, err := r.Queries.GetProject(ctx, item.ProjectID)
		if err != nil {
			return nil, ErrTokenScope
		}
		effective, member, err := EffectiveProjectRole(
			ctx, r.Queries, user, item.ProjectID,
		)
		if err != nil || !member {
			return nil, ErrTokenScope
		}
		if !roles.AtLeast(effective, "maintainer") {
			return nil, ErrTokenRoleCeiling
		}
		if err := r.validateProjectEnvironmentEligibility(
			ctx, project, item.EnvironmentID,
		); err != nil {
			return nil, err
		}
		if _, err := r.Queries.GetRunbook(ctx, db.GetRunbookParams{
			ID: item.RunbookID, ProjectID: item.ProjectID,
		}); err != nil {
			return nil, ErrTokenScope
		}
		version, err := r.Queries.GetRunbookVersion(
			ctx,
			db.GetRunbookVersionParams{
				ID:        item.VersionID,
				RunbookID: item.RunbookID,
			},
		)
		if err != nil {
			return nil, ErrTokenScope
		}
		release, err := r.Queries.GetRelease(ctx, version.ReleaseID)
		if err != nil || release.ProjectID != item.ProjectID {
			return nil, ErrTokenScope
		}
		digest, err := ComputeRunbookVersionDigest(
			ctx, r.Queries, version, release,
		)
		if err != nil {
			return nil, err
		}
		result = append(result, TokenRunbookGrant{
			ProjectID:     item.ProjectID,
			EnvironmentID: item.EnvironmentID,
			RunbookID:     item.RunbookID,
			VersionID:     item.VersionID,
			VersionDigest: digest,
		})
	}
	slices.SortFunc(result, compareRunbookGrants)
	return result, nil
}

func compareRunbookGrants(a, b TokenRunbookGrant) int {
	switch {
	case a.ProjectID != b.ProjectID:
		return cmpInt64(a.ProjectID, b.ProjectID)
	case a.EnvironmentID != b.EnvironmentID:
		return cmpInt64(a.EnvironmentID, b.EnvironmentID)
	case a.RunbookID != b.RunbookID:
		return cmpInt64(a.RunbookID, b.RunbookID)
	default:
		return cmpInt64(a.VersionID, b.VersionID)
	}
}

func cmpInt64(a, b int64) int {
	if a < b {
		return -1
	}
	if a > b {
		return 1
	}
	return 0
}

func (r *Repository) validateProjectEnvironmentEligibility(
	ctx context.Context,
	project db.Project,
	environmentID int64,
) error {
	if _, err := r.Queries.GetEnvironment(ctx, environmentID); err != nil {
		return ErrTokenScope
	}
	if !project.LifecycleID.Valid {
		return nil
	}
	stages, err := r.Queries.ListLifecycleStages(ctx, project.LifecycleID.Int64)
	if err != nil {
		return ErrTokenScope
	}
	for _, stage := range stages {
		if stage.EnvironmentID == environmentID {
			return nil
		}
	}
	return ErrTokenScope
}

// LoadTokenExecutePolicy reads the persisted execute policy and pinned grants
// for an execute-scoped token inside the caller's query context or transaction.
func LoadTokenExecutePolicy(
	ctx context.Context,
	q *db.Queries,
	tokenID string,
) (*TokenExecutePolicy, error) {
	row, err := q.GetApiTokenExecutePolicy(ctx, tokenID)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrTokenScope
		}
		return nil, err
	}
	policy := &TokenExecutePolicy{
		Coverage:      row.Coverage,
		AllowProjects: row.AllowProjects != 0,
		AllowRunbooks: row.AllowRunbooks != 0,
	}
	if policy.Coverage == ExecuteCoveragePinned {
		grantRows, err := q.ListApiTokenRunbookGrants(ctx, tokenID)
		if err != nil {
			return nil, err
		}
		policy.RunbookGrants = make([]TokenRunbookGrant, 0, len(grantRows))
		for _, g := range grantRows {
			policy.RunbookGrants = append(
				policy.RunbookGrants,
				TokenRunbookGrant{
					ProjectID:     g.ProjectID,
					EnvironmentID: g.EnvironmentID,
					RunbookID:     g.RunbookID,
					VersionID:     g.VersionID,
					VersionDigest: g.VersionDigest,
				},
			)
		}
	}
	return policy, nil
}

// ExecutePolicyValid performs structural validation on a loaded execute token.
func ExecutePolicyValid(grant TokenScope) bool {
	if grant.Scope != TokenScopeExecute || grant.Role != "" ||
		grant.Execute == nil || grant.ExpiresAt == nil {
		return false
	}
	switch grant.Execute.Coverage {
	case ExecuteCoverageGlobal:
		return len(grant.ProjectIDs) == 0 &&
			(grant.Execute.AllowProjects || grant.Execute.AllowRunbooks)
	case ExecuteCoverageScoped:
		return len(grant.ProjectIDs) > 0 &&
			(grant.Execute.AllowProjects || grant.Execute.AllowRunbooks)
	case ExecuteCoveragePinned:
		return len(grant.ProjectIDs) == 0 &&
			!grant.Execute.AllowProjects &&
			grant.Execute.AllowRunbooks &&
			len(grant.Execute.RunbookGrants) > 0
	default:
		return false
	}
}

// VerifyExecuteTokenForRunbookTx rechecks durable token expiry, revocation,
// execute grants, owner effective Maintainer authority, and pinned version
// digest inside the execution admission transaction.
func VerifyExecuteTokenForRunbookTx(
	ctx context.Context,
	q *db.Queries,
	inv TokenInvocation,
	projectID, environmentID, runbookID int64,
	version db.RunbookVersion,
	release db.Release,
) error {
	if inv.TokenID == "" {
		return nil
	}
	token, user, err := loadActiveTokenAndOwnerTx(ctx, q, inv)
	if err != nil {
		return err
	}
	if token.Scope != TokenScopeExecute {
		if inv.Scope == TokenScopeExecute {
			return ErrTokenExecutionDenied
		}
		return nil
	}
	if !token.ExpiresAt.Valid || token.ExpiresAt.Int64 <= time.Now().Unix() {
		return ErrTokenExecutionDenied
	}
	policy, err := LoadTokenExecutePolicy(ctx, q, token.ID)
	if err != nil || !policy.AllowRunbooks {
		return ErrTokenExecutionDenied
	}
	effective, member, err := EffectiveProjectRole(ctx, q, user, projectID)
	if err != nil || !member || !roles.AtLeast(effective, "maintainer") {
		return ErrTokenExecutionDenied
	}
	switch policy.Coverage {
	case ExecuteCoverageGlobal:
		return nil
	case ExecuteCoverageScoped:
		projectIDs, err := q.ListApiTokenProjectIDs(ctx, token.ID)
		if err != nil || !slices.Contains(projectIDs, projectID) {
			return ErrTokenExecutionDenied
		}
		return nil
	case ExecuteCoveragePinned:
		for _, g := range policy.RunbookGrants {
			if g.ProjectID == projectID &&
				g.EnvironmentID == environmentID &&
				g.RunbookID == runbookID &&
				g.VersionID == version.ID {
				digest, err := ComputeRunbookVersionDigest(
					ctx, q, version, release,
				)
				if err != nil {
					return err
				}
				if g.VersionDigest != digest {
					return ErrTokenVersionDigestMismatch
				}
				return nil
			}
		}
		return ErrTokenExecutionDenied
	default:
		return ErrTokenExecutionDenied
	}
}

// VerifyExecuteTokenForDeploymentTx rechecks durable token expiry, revocation,
// execute policy, selected projects, and owner effective Deployer authority
// inside the deployment admission transaction.
func VerifyExecuteTokenForDeploymentTx(
	ctx context.Context,
	q *db.Queries,
	inv TokenInvocation,
	projectID int64,
) error {
	if inv.TokenID == "" {
		return nil
	}
	token, user, err := loadActiveTokenAndOwnerTx(ctx, q, inv)
	if err != nil {
		return err
	}
	if token.Scope != TokenScopeExecute {
		if inv.Scope == TokenScopeExecute {
			return ErrTokenExecutionDenied
		}
		return nil
	}
	if !token.ExpiresAt.Valid || token.ExpiresAt.Int64 <= time.Now().Unix() {
		return ErrTokenExecutionDenied
	}
	policy, err := LoadTokenExecutePolicy(ctx, q, token.ID)
	if err != nil || !policy.AllowProjects {
		return ErrTokenExecutionDenied
	}
	effective, member, err := EffectiveProjectRole(ctx, q, user, projectID)
	if err != nil || !member || !roles.AtLeast(effective, "deployer") {
		return ErrTokenExecutionDenied
	}
	switch policy.Coverage {
	case ExecuteCoverageGlobal:
		return nil
	case ExecuteCoverageScoped:
		projectIDs, err := q.ListApiTokenProjectIDs(ctx, token.ID)
		if err != nil || !slices.Contains(projectIDs, projectID) {
			return ErrTokenExecutionDenied
		}
		return nil
	default:
		return ErrTokenExecutionDenied
	}
}

func loadActiveTokenAndOwnerTx(
	ctx context.Context,
	q *db.Queries,
	inv TokenInvocation,
) (db.GetApiTokenByIDRow, db.User, error) {
	token, err := q.GetApiTokenByID(ctx, inv.TokenID)
	if err != nil {
		return db.GetApiTokenByIDRow{}, db.User{}, ErrTokenExecutionDenied
	}
	if inv.UserID != 0 && token.UserID != inv.UserID {
		return db.GetApiTokenByIDRow{}, db.User{}, ErrTokenExecutionDenied
	}
	if token.ExpiresAt.Valid && token.ExpiresAt.Int64 <= time.Now().Unix() {
		return db.GetApiTokenByIDRow{}, db.User{}, ErrTokenExecutionDenied
	}
	user, err := q.GetUserByID(ctx, token.UserID)
	if err != nil {
		return db.GetApiTokenByIDRow{}, db.User{}, ErrTokenExecutionDenied
	}
	return token, user, nil
}

func verifyExecuteRetryRunbookOwnershipTx(
	ctx context.Context,
	q *db.Queries,
	inv TokenInvocation,
	sourceDeploymentID int64,
) error {
	token, err := q.GetApiTokenByID(ctx, inv.TokenID)
	if err != nil {
		return ErrTokenExecutionDenied
	}
	if token.Scope != TokenScopeExecute {
		if inv.Scope == TokenScopeExecute {
			return ErrTokenExecutionDenied
		}
		return nil
	}
	source, err := q.GetRunbookExecutionByDeployment(ctx, sourceDeploymentID)
	if err != nil || !source.InvokingTokenID.Valid ||
		source.InvokingTokenID.String != inv.TokenID {
		return ErrTokenExecutionDenied
	}
	return nil
}

func verifyExecuteRetryDeploymentOwnershipTx(
	ctx context.Context,
	q *db.Queries,
	inv TokenInvocation,
	sourceDeploymentID int64,
) error {
	token, err := q.GetApiTokenByID(ctx, inv.TokenID)
	if err != nil {
		return ErrTokenExecutionDenied
	}
	if token.Scope != TokenScopeExecute {
		if inv.Scope == TokenScopeExecute {
			return ErrTokenExecutionDenied
		}
		return nil
	}
	source, err := q.GetDeployment(ctx, sourceDeploymentID)
	if err != nil || source.Kind != "deployment" ||
		!source.InvokingTokenID.Valid ||
		source.InvokingTokenID.String != inv.TokenID {
		return ErrTokenExecutionDenied
	}
	return nil
}

func saveTokenExecutePolicyTx(
	ctx context.Context,
	q *db.Queries,
	id string,
	grant TokenScope,
) error {
	if err := q.DeleteApiTokenRunbookGrants(ctx, id); err != nil {
		return err
	}
	if err := q.DeleteApiTokenExecutePolicy(ctx, id); err != nil {
		return err
	}
	if grant.Scope != TokenScopeExecute || grant.Execute == nil {
		return nil
	}
	allowProjects := int64(0)
	if grant.Execute.AllowProjects {
		allowProjects = 1
	}
	allowRunbooks := int64(0)
	if grant.Execute.AllowRunbooks {
		allowRunbooks = 1
	}
	if err := q.SetApiTokenExecutePolicy(ctx, db.SetApiTokenExecutePolicyParams{
		TokenID:       id,
		Coverage:      grant.Execute.Coverage,
		AllowProjects: allowProjects,
		AllowRunbooks: allowRunbooks,
	}); err != nil {
		return err
	}
	for _, item := range grant.Execute.RunbookGrants {
		if err := q.AddApiTokenRunbookGrant(ctx, db.AddApiTokenRunbookGrantParams{
			TokenID:       id,
			ProjectID:     item.ProjectID,
			EnvironmentID: item.EnvironmentID,
			RunbookID:     item.RunbookID,
			VersionID:     item.VersionID,
			VersionDigest: item.VersionDigest,
		}); err != nil {
			return err
		}
	}
	return nil
}
