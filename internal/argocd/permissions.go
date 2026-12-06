package argocd

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"

	"github.com/gobwas/glob"
)

// Permission identifies the exact ArgoCD RBAC object for one operation.
// swagger:model ArgoPermission
type Permission struct {
	Resource string `json:"resource"`
	Action   string `json:"action"`
	Object   string `json:"object"`
}

type PermissionError struct{ Permission }

func (e *PermissionError) Error() string {
	return fmt.Sprintf(
		"ArgoCD token needs %s, %s on %q.",
		e.Resource,
		e.Action,
		e.Object,
	)
}

var ErrPermissionUnverified = errors.New("ArgoCD could not verify permissions")

// RequirePermission asks ArgoCD to evaluate its own RBAC rules without a write.
func (c *Client) RequirePermission(ctx context.Context, p Permission) error {
	// Stock ArgoCD interprets scheme://host as project/namespace/name for
	// clusters, and tests scheme:/host instead of the original URL.
	if p.Resource == "clusters" && strings.Count(p.Object, "/") == 2 &&
		strings.Contains(p.Object, "//") {
		return ErrPermissionUnverified
	}
	u, _ := url.Parse(c.config.URL)
	u = u.JoinPath("api", "v1", "account", "can-i", p.Resource, p.Action)
	u.RawPath = u.EscapedPath() + "/" + url.PathEscape(p.Object)
	u.Path += "/" + p.Object
	var result struct {
		Value string `json:"value"`
	}
	err := c.requestURL(ctx, http.MethodGet, u, nil, &result)
	switch {
	case errors.Is(err, ErrMissing):
		return ErrPermissionUnverified
	case err != nil:
		return err
	case result.Value == "yes":
		return nil
	case result.Value == "no":
		return &PermissionError{p}
	default:
		return ErrPermissionUnverified
	}
}

func (c *Client) applicationPermissions(
	ctx context.Context,
	verbs ...string,
) ([]Permission, error) {
	namespace, err := c.controllerNamespace(ctx)
	if err != nil {
		if (errors.Is(err, ErrDenied) || errors.Is(err, ErrUnavailable)) &&
			!errors.Is(err, ErrCertificate) && ctx.Err() == nil &&
			errors.Is(c.CheckAuthentication(ctx), ErrAuthentication) {
			return nil, ErrAuthentication
		}
		return nil, err
	}
	object := c.config.Project + "/"
	if c.config.AppNamespace != namespace {
		object += c.config.AppNamespace + "/"
	}
	object += c.config.Application
	permissions := make([]Permission, 0, len(verbs))
	for _, verb := range verbs {
		permissions = append(
			permissions,
			Permission{"applications", verb, object},
		)
	}
	return permissions, nil
}

// CheckApplicationPermissions returns a warning when the server cannot attest RBAC.
func (c *Client) CheckApplicationPermissions(
	ctx context.Context,
	verbs ...string,
) ([]string, error) {
	permissions, err := c.applicationPermissions(ctx, verbs...)
	if errors.Is(err, ErrMissing) || errors.Is(err, ErrDenied) {
		return []string{
			"ArgoCD did not expose its installation namespace for Application permission checks.",
		}, nil
	}
	if err != nil {
		return nil, err
	}
	return c.checkPermissions(ctx, permissions)
}

// ReviewSyncOverride records a warning if this ArgoCD instance could require
// an override grant for a pinned revision. ArgoCD's settings API omits that
// policy flag, so lack of the grant here cannot block a normal sync.
func (c *Client) ReviewSyncOverride(
	ctx context.Context,
	app Application,
) []string {
	for i, source := range app.sources {
		if i < len(app.Revisions) && source.TargetRevision != app.Revisions[i] {
			return c.reviewOverridePermission(ctx)
		}
	}
	return nil
}

func (c *Client) reviewOverridePermission(ctx context.Context) []string {
	permissions, err := c.applicationPermissions(ctx, "override")
	if err != nil {
		return nil
	}
	p := permissions[0]
	if err := c.RequirePermission(ctx, p); err == nil {
		return nil
	}
	return []string{fmt.Sprintf(
		"If ArgoCD requires override for pinned revisions, grant applications, override on %q.",
		p.Object,
	)}
}

func (c *Client) checkPermissions(
	ctx context.Context,
	permissions []Permission,
) ([]string, error) {
	var warnings []string
	for _, p := range permissions {
		err := c.RequirePermission(ctx, p)
		if errors.Is(err, ErrPermissionUnverified) {
			warnings = append(
				warnings,
				fmt.Sprintf(
					"ArgoCD could not verify %s, %s on %q.",
					p.Resource,
					p.Action,
					p.Object,
				),
			)
			continue
		}
		if errors.Is(err, ErrDenied) {
			return nil, ErrAuthentication
		}
		if err != nil {
			return nil, err
		}
	}
	return warnings, nil
}

// CheckPackageTarget verifies read access and sync without assuming that an
// Application or AppProject will need to be created or updated.
func (c *Client) CheckPackageTarget(
	ctx context.Context,
	destination Destination,
) ([]string, error) {
	warnings, err := c.CheckApplicationPermissions(ctx, "get", "sync")
	if err != nil {
		return nil, err
	}
	clusters, err := c.clusters(ctx)
	if err != nil {
		return nil, err
	}
	for _, cluster := range clusters {
		if destination.Server != "" &&
			strings.TrimRight(
				cluster.Server,
				"/",
			) != strings.TrimRight(
				destination.Server,
				"/",
			) ||
			destination.Server == "" && cluster.Name != destination.Name {
			continue
		}
		if len(cluster.Namespaces) > 0 &&
			!slices.Contains(cluster.Namespaces, destination.Namespace) {
			return nil, &FieldError{
				Field:   "destination_namespace",
				Message: "The ArgoCD cluster registration excludes this workload namespace.",
			}
		}
		// The cluster collection already filters items by their get permission.
		return warnings, nil
	}
	if destination.Server == "" {
		return nil, ErrClusterNotReadable
	}
	return nil, &FieldError{
		Field: "cluster_name",
		Message: fmt.Sprintf(
			"ArgoCD did not list cluster %q. Check its registration and clusters, get permission.",
			destination.Server,
		),
	}
}

// CheckPackagePermissions evaluates the operations implied by the frozen plan.
func (c *Client) CheckPackagePermissions(
	ctx context.Context,
	definition ManagedDefinition,
	current ManagedApplication,
	username string,
) ([]string, error) {
	var verb string
	switch {
	case current.Application.UID == "":
		verb = "create"
	case !c.ManagedMatches(current, definition):
		verb = "update"
	}
	var warnings []string
	if verb != "" {
		checked, err := c.CheckApplicationPermissions(ctx, verb)
		if err != nil {
			return nil, err
		}
		warnings = checked
	}
	permissions := []Permission{
		c.repositoryPermission("get", definition.RepositoryURL),
	}
	if definition.RequiresAppProjectRead() {
		permissions = append(
			permissions,
			Permission{"projects", "get", c.config.Project},
		)
	}
	if definition.AppProject != nil {
		permissions = append(
			permissions,
			Permission{"projects", "create", c.config.Project},
		)
	}
	if update := definition.AppProjectUpdate; update != nil {
		permissions = append(
			permissions,
			Permission{"projects", "update", c.config.Project},
		)
		if update.RepositoryURL != "" {
			permissions = append(
				permissions,
				Permission{"repositories", "update", update.RepositoryURL},
			)
		}
		for _, server := range update.ClusterServers {
			permissions = append(
				permissions,
				Permission{"clusters", "update", server},
			)
		}
	}
	checked, err := c.checkPermissions(ctx, permissions)
	if err != nil {
		return nil, err
	}
	warnings = append(warnings, checked...)
	repoErr := c.ReadManagedRepository(ctx, definition.RepositoryURL, username)
	if repoErr != nil && !errors.Is(repoErr, ErrMissing) {
		return nil, repoErr
	}
	if definition.AppProject == nil && definition.AppProjectUpdate == nil &&
		(definition.NamespaceScope == "" || !definition.Preflight) {
		warning, err := c.checkExistingPackagePolicy(
			ctx,
			definition,
			repoErr == nil,
		)
		if err != nil {
			return nil, err
		}
		if warning != "" {
			warnings = append(warnings, warning)
		}
	}
	if repoErr != nil {
		checked, err = c.CheckRepositoryCreatePermission(
			ctx,
			definition.RepositoryURL,
		)
		if err != nil {
			return nil, err
		}
		warnings = append(warnings, checked...)
		warnings = append(
			warnings,
			"ArgoCD can check the private Helm index after it registers the source during deployment.",
		)
	} else {
		if err := c.CheckManagedRepositoryIndex(ctx, definition.RepositoryURL); errors.Is(
			err,
			ErrPermissionUnverified,
		) {
			warnings = append(
				warnings,
				"This ArgoCD instance did not expose a private Helm index check.",
			)
		} else if err != nil {
			return nil, err
		}
	}
	return warnings, nil
}

func (c *Client) checkExistingPackagePolicy(
	ctx context.Context,
	definition ManagedDefinition,
	registeredSource bool,
) (string, error) {
	const unverified = "DurpDeploy could not verify effective AppProject policy for the private Helm source and workload destination."
	policy, err := c.readNamespacePolicy(ctx, nil)
	if err != nil && definition.RequiresAppProjectRead() {
		return "", err
	}
	if errors.Is(err, ErrDenied) {
		if err := c.CheckAuthentication(ctx); err != nil {
			return "", err
		}
		if errors.Is(err, ErrMissing) {
			return unverified, nil
		}
		return fmt.Sprintf(
			"DurpDeploy could not read AppProject %q with this token. ArgoCD will enforce the project policy before applying the Application.",
			c.config.Project,
		), nil
	}
	if err != nil {
		return "", err
	}
	allowed, denied := packageSourcePolicy(
		policy.Sources,
		definition.RepositoryURL,
	)
	if denied {
		return "", &FieldError{
			Field:   "app_project",
			Message: "The ArgoCD AppProject denies this environment's private chart source.",
		}
	}
	if registeredSource && !allowed && !slices.ContainsFunc(
		policy.repositories,
		func(repo ManagedRepository) bool {
			return repo.Project == c.config.Project &&
				repo.URL == definition.RepositoryURL
		},
	) {
		return "", &FieldError{
			Field:   "app_project",
			Message: "ArgoCD did not include the registered private chart source in this AppProject.",
		}
	}
	if policy.inherited {
		return unverified, nil
	}
	namespaceVerified, err := policy.checkApplicationNamespace(
		c.config.AppNamespace,
	)
	if err != nil {
		return "", err
	}
	destinationVerified, err := c.checkLiteralPackageDestination(
		ctx, policy, definition.Destination,
	)
	if err != nil {
		return "", err
	}
	if !allowed && !registeredSource {
		return "ArgoCD will verify the AppProject's source policy after it registers the private Helm repository.", nil
	}
	if !namespaceVerified || !destinationVerified {
		return unverified, nil
	}
	return "", nil
}

func (c *Client) checkLiteralPackageDestination(
	ctx context.Context, policy namespacePolicy, target Destination,
) (bool, error) {
	if !policy.literalDestinations() {
		return false, nil
	}
	server, err := c.packageClusterServer(ctx, target)
	if err != nil {
		return false, err
	}
	target = Destination{Server: server, Namespace: target.Namespace}
	if !slices.Contains(policy.Destinations, target) {
		return false, &FieldError{
			Field:   "app_project",
			Message: "Allow this environment's cluster and workload namespace in the ArgoCD AppProject.",
		}
	}
	return true, nil
}

// CheckRegisteredPackagePolicy verifies the exact scoped repository and its
// effective external AppProject policy before changing the Application.
func (c *Client) CheckRegisteredPackagePolicy(
	ctx context.Context,
	definition ManagedDefinition,
	username string,
) error {
	if err := c.ReadManagedRepository(ctx, definition.RepositoryURL, username); err != nil {
		return err
	}
	if definition.NamespaceScope != "" {
		return nil
	}
	_, err := c.checkExistingPackagePolicy(ctx, definition, true)
	return err
}

func packageSourcePolicy(rules []string, source string) (allowed, denied bool) {
	source = normalizePackageSource(source)
	for _, rule := range rules {
		pattern, negative := strings.CutPrefix(rule, "!")
		pattern = normalizePackageSource(pattern)
		if !negative && pattern == "*" {
			allowed = true
			continue
		}
		matcher, err := glob.Compile(pattern, '/')
		matches := err == nil && matcher.Match(source)
		if negative && matches {
			return false, true
		}
		allowed = allowed || negative || matches
	}
	return allowed, false
}

// ArgoCD normalizes repository URLs and source patterns before matching.
func normalizePackageSource(source string) string {
	trimmed := strings.TrimSuffix(
		strings.ToLower(strings.TrimSpace(source)),
		".git",
	)
	u, err := url.Parse(trimmed)
	if err != nil {
		return ""
	}
	return strings.TrimPrefix(u.String(), "ssh://")
}

func (c *Client) CheckRepositoryCreatePermission(
	ctx context.Context,
	repositoryURL string,
) ([]string, error) {
	return c.checkPermissions(
		ctx,
		[]Permission{c.repositoryPermission("create", repositoryURL)},
	)
}

// ConfirmedAuthDenial excludes intentionally ambiguous resource-not-found
// responses. Callers must also establish that they have not submitted sync.
func ConfirmedAuthDenial(err error) bool {
	var permission *PermissionError
	return errors.As(err, &permission) || errors.Is(err, ErrAuthentication) ||
		errors.Is(err, ErrDenied) && !errors.Is(err, ErrMissing)
}
