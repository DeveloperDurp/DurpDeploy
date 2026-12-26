package pages

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"durpdeploy/internal/db"
	"durpdeploy/internal/repository"
)

type TokenSettingsView struct {
	Projects        []db.Project
	Environments    []db.Environment
	RunbookVersions []db.ListAllRunbookVersionsForTokenPickerRow
	Selections      map[string][]int64
	ExecutePolicies map[string]*repository.TokenExecutePolicy
	Form            repository.TokenScope
	Name            string
	FormTokenID     string
	MissingProjects bool
	BasePath        string
	TargetUser      *db.User
}

func (v TokenSettingsView) basePath() string {
	if v.BasePath != "" {
		return v.BasePath
	}
	return "/settings/tokens"
}

func (v TokenSettingsView) tokenForm(
	token db.ListApiTokensByUserRow,
) repository.TokenScope {
	if token.ID == v.FormTokenID {
		return v.Form
	}
	grant := repository.TokenScope{
		Scope:      token.Scope,
		Role:       token.TokenRole,
		ProjectIDs: v.Selections[token.ID],
		Execute:    v.ExecutePolicies[token.ID],
	}
	if token.ExpiresAt.Valid {
		exp := token.ExpiresAt.Int64
		grant.ExpiresAt = &exp
	}
	return grant
}

func tokenProjectNames(ids []int64, projects []db.Project) string {
	names := make([]string, 0, len(ids))
	for _, id := range ids {
		name := fmt.Sprintf("Project %d", id)
		for _, project := range projects {
			if project.ID == id {
				name = project.Name
				break
			}
		}
		names = append(names, name)
	}
	return strings.Join(names, ", ")
}

func tokenExecuteCoverage(grant repository.TokenScope) string {
	if grant.Execute != nil && grant.Execute.Coverage != "" {
		return grant.Execute.Coverage
	}
	return repository.ExecuteCoverageScoped
}

func tokenExecuteAllowProjects(grant repository.TokenScope) bool {
	if grant.Execute == nil {
		return true
	}
	return grant.Execute.AllowProjects
}

func tokenExecuteAllowRunbooks(grant repository.TokenScope) bool {
	if grant.Execute == nil {
		return true
	}
	return grant.Execute.AllowRunbooks
}

func tokenExpiresAtInput(exp *int64) string {
	if exp == nil || *exp <= 0 {
		return ""
	}
	return time.Unix(*exp, 0).UTC().Format("2006-01-02T15:04")
}

func tokenPinnedGrantsJSON(
	grant repository.TokenScope,
	projects []db.Project,
	envs []db.Environment,
	versions []db.ListAllRunbookVersionsForTokenPickerRow,
) string {
	type pinnedGrantItem struct {
		Value string `json:"value"`
		Label string `json:"label"`
	}
	if grant.Execute == nil || len(grant.Execute.RunbookGrants) == 0 {
		return "[]"
	}
	items := make([]pinnedGrantItem, 0, len(grant.Execute.RunbookGrants))
	for _, g := range grant.Execute.RunbookGrants {
		val := fmt.Sprintf(
			"%d:%d:%d:%d",
			g.ProjectID, g.EnvironmentID, g.RunbookID, g.VersionID,
		)
		label := formatPinnedGrantLabel(g, projects, envs, versions)
		items = append(items, pinnedGrantItem{Value: val, Label: label})
	}
	raw, err := json.Marshal(items)
	if err != nil {
		return "[]"
	}
	return string(raw)
}

func formatPinnedGrantLabel(
	g repository.TokenRunbookGrant,
	projects []db.Project,
	envs []db.Environment,
	versions []db.ListAllRunbookVersionsForTokenPickerRow,
) string {
	projName := fmt.Sprintf("Project %d", g.ProjectID)
	for _, p := range projects {
		if p.ID == g.ProjectID {
			projName = p.Name
			break
		}
	}
	envName := fmt.Sprintf("Env %d", g.EnvironmentID)
	for _, e := range envs {
		if e.ID == g.EnvironmentID {
			envName = e.Name
			break
		}
	}
	rbLabel := fmt.Sprintf("Runbook %d v%d", g.RunbookID, g.VersionID)
	for _, v := range versions {
		if v.RunbookID == g.RunbookID && v.VersionID == g.VersionID {
			rbLabel = fmt.Sprintf("%s v%d", v.RunbookName, v.VersionNumber)
			break
		}
	}
	return fmt.Sprintf("%s · %s @ %s", projName, rbLabel, envName)
}

func tokenExecuteSummary(
	policy *repository.TokenExecutePolicy,
	ids []int64,
	view TokenSettingsView,
) (string, string) {
	if policy == nil {
		return "Execute", "Execute-only token"
	}
	switch policy.Coverage {
	case repository.ExecuteCoverageGlobal:
		targets := executeTargetsLabel(policy)
		label := "Execute · Global · " + targets
		return label, "All accessible projects (" + targets + ")"
	case repository.ExecuteCoverageScoped:
		targets := executeTargetsLabel(policy)
		names := tokenProjectNames(ids, view.Projects)
		label := "Execute · " + targets + " · " + names
		return label, label
	case repository.ExecuteCoveragePinned:
		n := len(policy.RunbookGrants)
		label := fmt.Sprintf("Execute · Pinned (%d)", n)
		if n == 1 {
			label = "Execute · " + formatPinnedGrantLabel(
				policy.RunbookGrants[0],
				view.Projects, view.Environments, view.RunbookVersions,
			)
		}
		parts := make([]string, 0, n)
		for _, g := range policy.RunbookGrants {
			parts = append(parts, formatPinnedGrantLabel(
				g, view.Projects, view.Environments, view.RunbookVersions,
			))
		}
		return label, strings.Join(parts, "; ")
	default:
		return "Execute", "Execute-only token"
	}
}

func executeTargetsLabel(policy *repository.TokenExecutePolicy) string {
	targets := make([]string, 0, 2)
	if policy.AllowProjects {
		targets = append(targets, "projects")
	}
	if policy.AllowRunbooks {
		targets = append(targets, "runbooks")
	}
	if len(targets) == 0 {
		return "none"
	}
	return strings.Join(targets, " + ")
}

func isTokenExpired(expiresAt sql.NullInt64) bool {
	return expiresAt.Valid && expiresAt.Int64 <= time.Now().Unix()
}
