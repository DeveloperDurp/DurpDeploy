package pages

import (
	"durpdeploy/internal/argocd"
	"durpdeploy/internal/repository"
	"fmt"
	"net/url"
	"strconv"
	"strings"
)

const ArgoDeployFocus = "#deployment-flow"
const argoTargetFocus = "#argo-selected-stage"

// ArgoDeployPath links to the shared form with the known selections.
func ArgoDeployPath(projectID, releaseID, environmentID int64) string {
	path := fmt.Sprintf("/projects/%d/deploy?operation=argocd", projectID)
	if releaseID > 0 {
		path += "&release_id=" + strconv.FormatInt(releaseID, 10)
	}
	return ArgoEnvironmentPath(path, environmentID)
}

func argoWorkloadPath(projectID, environmentID int64, name string) string {
	path := fmt.Sprintf(
		"/projects/%d/argocd/deployments/%s",
		projectID,
		url.PathEscape(name),
	)
	return ArgoEnvironmentPath(path, environmentID)
}

func argoComponentPath(
	projectID, environmentID int64,
	key argocd.ComponentKey,
) string {
	query := argoComponentQuery(environmentID, key)
	return fmt.Sprintf(
		"/projects/%d/argocd/resources?%s", projectID, query.Encode(),
	)
}

func argoManifestPath(
	projectID, environmentID int64,
	key argocd.ComponentKey,
	view string,
) string {
	query := argoComponentQuery(environmentID, key)
	if view != "diff" {
		query.Set("view", view)
	}
	return fmt.Sprintf(
		"/projects/%d/argocd/resources/manifest?%s", projectID, query.Encode(),
	)
}

func argoComponentQuery(
	environmentID int64,
	key argocd.ComponentKey,
) url.Values {
	query := url.Values{
		"group": {key.Group},
		"kind":  {key.Kind},
		"name":  {key.Name},
	}
	if environmentID != 0 {
		query.Set("environment_id", strconv.FormatInt(environmentID, 10))
	}
	return query
}

type ArgoSetupReturn struct {
	Enabled       bool
	NewTarget     bool
	EnvironmentID int64
}

func (target ArgoSetupReturn) WithTarget(path string) string {
	path = ArgoEnvironmentPath(path, target.EnvironmentID)
	if !target.NewTarget {
		return path
	}
	if strings.Contains(path, "?") {
		return path + "&new_target=1"
	}
	return path + "?new_target=1"
}

func argoSavedEnvironment(revision, environmentID int64) int64 {
	if revision > 0 {
		return environmentID
	}
	return 0
}

func argoEnvironmentDescription(name string) string {
	switch strings.ToLower(name) {
	case "dev":
		return "Development"
	case "tst":
		return "Test"
	case "prod", "prd":
		return "Production"
	default:
		return ""
	}
}

func argoEnvironmentLabel(name string) string {
	if description := argoEnvironmentDescription(name); description != "" {
		return name + " · " + description
	}
	return name
}

func argoTargetForEnvironment(
	targets []repository.ArgoTarget,
	environmentID int64,
) *repository.ArgoTarget {
	for i := range targets {
		if targets[i].EnvironmentID == environmentID {
			return &targets[i]
		}
	}
	return nil
}

// ArgoEnvironmentPath keeps the selected target on project-local links.
func ArgoEnvironmentPath(path string, environmentID int64) string {
	if environmentID == 0 {
		return path
	}
	separator := "?"
	if strings.Contains(path, "?") {
		separator = "&"
	}
	return path + separator + "environment_id=" + strconv.FormatInt(
		environmentID,
		10,
	)
}
