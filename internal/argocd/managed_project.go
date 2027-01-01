package argocd

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"slices"
	"strings"

	"golang.org/x/mod/semver"
)

type ManagedAppProject struct {
	Name                string `json:"name"`
	Server              string `json:"server"`
	ControllerNamespace string `json:"controller_namespace"`
}

const managedNamespaceAnnotation = "durpdeploy.io/create-workload-namespace"
const namespaceSingleTarget = "true"
const namespaceSharedTargets = "shared"

var ErrAppProjectPolicyPending = errors.New("ArgoCD policy cache pending")

func (definition ManagedDefinition) AppProjectName() string {
	if definition.AppProject == nil {
		return ""
	}
	return definition.AppProject.Name
}

// RequiresAppProjectRead identifies policy DurpDeploy must verify directly.
func (definition ManagedDefinition) RequiresAppProjectRead() bool {
	return definition.AppProjectReadRequired || definition.AppProject != nil ||
		definition.AppProjectUpdate != nil || definition.NamespaceScope != "" ||
		definition.NamespaceServer != ""
}

type appProjectWire struct {
	Metadata struct {
		Name        string            `json:"name"`
		Namespace   string            `json:"namespace"`
		UID         string            `json:"uid,omitempty"`
		Version     string            `json:"resourceVersion,omitempty"`
		Annotations map[string]string `json:"annotations,omitempty"`
	} `json:"metadata"`
	Spec json.RawMessage `json:"spec"`
	raw  json.RawMessage
}

func (c *Client) controllerNamespace(ctx context.Context) (string, error) {
	var settings struct {
		ControllerNamespace string `json:"controllerNamespace"`
	}
	u, _ := url.Parse(c.config.URL)
	err := c.requestURL(
		ctx,
		http.MethodGet,
		u.JoinPath("api", "v1", "settings"),
		nil,
		&settings,
	)
	if err == nil && !validNamespace(settings.ControllerNamespace) {
		err = ErrUnavailable
	}
	return settings.ControllerNamespace, err
}

func (c *Client) appProjectURL() *url.URL {
	u, _ := url.Parse(c.config.URL)
	return u.JoinPath("api", "v1", "projects")
}

func (c *Client) readAppProject(ctx context.Context) (appProjectWire, error) {
	var current appProjectWire
	u := c.appProjectURL().JoinPath(c.config.Project)
	var raw json.RawMessage
	err := c.requestURL(ctx, http.MethodGet, u, nil, &raw)
	if err == nil && (json.Unmarshal(raw, &current) != nil ||
		current.Metadata.Name != c.config.Project) {
		err = ErrChanged
	}
	current.raw = raw
	return current, err
}

// PlanAppProject freezes the policy for a new or explicitly enabled AppProject.
func (c *Client) PlanAppProject(
	ctx context.Context,
	definition *ManagedDefinition,
	canCreate bool,
	createdByProject func(owner, operation, namespace, uid string) (bool, error),
) error {
	current, err := c.readAppProject(ctx)
	if err == nil {
		return c.planExistingAppProject(
			ctx,
			definition,
			current,
			createdByProject,
		)
	}
	if !errors.Is(err, ErrMissing) {
		if errors.Is(err, ErrDenied) {
			if !definition.RequiresAppProjectRead() {
				return nil
			}
			if _, permissionErr := c.checkPermissions(ctx, []Permission{{"projects", "get", c.config.Project}}); permissionErr != nil {
				return permissionErr
			}
		}
		return err
	}
	if !canCreate {
		if definition.RequiresAppProjectRead() {
			return err
		}
		return nil
	}
	project := &ManagedAppProject{
		Name: c.config.Project,
	}
	project.Server, err = c.packageClusterServer(ctx, definition.Destination)
	if err != nil {
		return err
	}
	project.ControllerNamespace, err = c.controllerNamespace(ctx)
	if err != nil {
		return err
	}
	createNamespace, err := c.planNamespaceCreation(ctx, Destination{
		Server: project.Server, Namespace: definition.Destination.Namespace,
	})
	if err != nil {
		return err
	}
	if createNamespace {
		definition.NamespaceServer = project.Server
	}
	definition.AppProject = project
	definition.AllResourceKinds = true
	planned, err := c.plannedAppProject(*definition)
	if err != nil {
		return err
	}
	definition.NamespaceScope, err = namespacePolicyFingerprint(
		planned.Spec,
		project.Server,
	)
	return err
}

func (c *Client) planExistingAppProject(
	ctx context.Context,
	definition *ManagedDefinition,
	project appProjectWire,
	createdByProject func(owner, operation, namespace, uid string) (bool, error),
) error {
	mode := project.Metadata.Annotations[managedNamespaceAnnotation]
	ownedCandidate := createdByProject != nil &&
		project.Metadata.Annotations[managedOwnerAnnotation] != "" &&
		project.Metadata.Annotations[managedOperationAnnotation] != ""
	if mode != namespaceSingleTarget && mode != namespaceSharedTargets &&
		!ownedCandidate {
		return nil
	}
	server, err := c.packageClusterServer(ctx, definition.Destination)
	if err != nil {
		if mode == namespaceSharedTargets {
			return err
		}
		return nil
	}
	policy, err := c.readNamespacePolicy(ctx, &project)
	if err != nil {
		if mode == namespaceSharedTargets {
			return err
		}
		return nil
	}
	namespaceVerified, err := policy.checkApplicationNamespace(
		c.config.AppNamespace,
	)
	if err != nil {
		return err
	}
	target := Destination{
		Server:    server,
		Namespace: definition.Destination.Namespace,
	}
	planned, err := c.planAppProjectUpdate(
		ctx, definition, project, policy, target, createdByProject,
	)
	if err != nil || planned {
		return err
	}
	if err := policy.checkPackageTarget(target, definition.RepositoryURL); err != nil {
		return err
	}
	digest, err := policy.namespaceScope(
		target,
		definition.RepositoryURL,
		c.config.AppNamespace,
	)
	if err != nil && mode == namespaceSharedTargets {
		return &FieldError{
			Field:   "app_project",
			Message: "Use exact workload destinations, chart sources, and any planned Namespace rules on the shared AppProject.",
		}
	}
	if err == nil {
		definition.NamespaceScope = digest
		if digest != "" && !namespaceVerified {
			definition.Warnings = append(
				definition.Warnings,
				"DurpDeploy could not verify the AppProject policy for the Application's resource namespace.",
			)
		}
		if policy.allowsWorkloadNamespace(target.Namespace) {
			createNamespace, err := c.planNamespaceCreation(ctx, target)
			if err != nil {
				return err
			}
			if createNamespace {
				definition.NamespaceServer = server
			}
		}
	}
	return nil
}

func (c *Client) clusterPermitsNamespaceCreation(
	ctx context.Context,
	target Destination,
) bool {
	clusters, err := c.clusters(ctx)
	if err != nil {
		return false
	}
	for _, cluster := range clusters {
		if strings.TrimRight(cluster.Server, "/") == target.Server {
			// A namespace entry describes the cluster's registration scope.
			return len(cluster.Namespaces) == 0 || cluster.ClusterResources &&
				slices.Contains(cluster.Namespaces, target.Namespace)
		}
	}
	return false
}

func (c *Client) packageClusterServer(
	ctx context.Context,
	dest Destination,
) (string, error) {
	if dest.Server != "" {
		return dest.Server, nil
	}
	return c.ClusterServer(ctx, dest.Name)
}

func (c *Client) CheckNamespaceScope(
	ctx context.Context,
	definition ManagedDefinition,
) error {
	if definition.NamespaceServer == "" && definition.NamespaceScope == "" {
		return nil
	}
	server, err := c.packageClusterServer(ctx, definition.Destination)
	if err != nil {
		return ErrChanged
	}
	target := Destination{
		Server:    server,
		Namespace: definition.Destination.Namespace,
	}
	if definition.NamespaceServer != "" &&
		(server != definition.NamespaceServer || !c.clusterPermitsNamespaceCreation(ctx, target)) {
		return ErrChanged
	}
	var declared *appProjectWire
	if definition.NamespaceScope != "" {
		project, err := c.readAppProject(ctx)
		if err != nil {
			return err
		}
		declared = &project
	}
	policy, err := c.readNamespacePolicy(ctx, declared)
	if err != nil {
		if errors.Is(err, ErrChanged) && !policy.inherited &&
			reviewedAppProjectPolicy(definition, declared, server) {
			return ErrAppProjectPolicyPending
		}
		return err
	}
	digest, err := policy.namespaceScope(
		target,
		definition.RepositoryURL,
		c.config.AppNamespace,
	)
	if err != nil || digest != definition.NamespaceScope {
		return ErrChanged
	}
	return nil
}

func reviewedAppProjectPolicy(
	definition ManagedDefinition, current *appProjectWire, server string,
) bool {
	if definition.AppProjectUpdate == nil || current == nil ||
		current.Metadata.UID != definition.AppProjectUpdate.UID ||
		current.Metadata.Annotations[managedNamespaceAnnotation] != namespaceSharedTargets {
		return false
	}
	scope, err := namespacePolicyFingerprint(current.Spec, server)
	return err == nil && scope == definition.NamespaceScope
}

type namedClusterResource struct {
	Group string `json:"group"`
	Kind  string `json:"kind"`
	Name  string `json:"name,omitempty"`
}

// NamespaceResource identifies one allowed Kubernetes resource group and kind.
type NamespaceResource struct {
	Group string `json:"group"`
	Kind  string `json:"kind"`
}

var allKinds = NamespaceResource{Group: "*", Kind: "*"}
var allClusterKinds = namedClusterResource{Group: "*", Kind: "*"}

// Preserve the exact policy of plans approved before wildcard support.
var packageNamespaceResources = []NamespaceResource{
	{Group: "", Kind: "ConfigMap"},
	{Group: "", Kind: "Endpoints"},
	{Group: "", Kind: "PersistentVolumeClaim"},
	{Group: "", Kind: "Pod"},
	{Group: "", Kind: "Secret"},
	{Group: "", Kind: "Service"},
	{Group: "apps", Kind: "DaemonSet"},
	{Group: "apps", Kind: "Deployment"},
	{Group: "apps", Kind: "ReplicaSet"},
	{Group: "apps", Kind: "StatefulSet"},
	{Group: "cert-manager.io", Kind: "Certificate"},
	{Group: "cert-manager.io", Kind: "CertificateRequest"},
	{Group: "discovery.k8s.io", Kind: "EndpointSlice"},
	{Group: "external-secrets.io", Kind: "ExternalSecret"},
	{Group: "networking.k8s.io", Kind: "Ingress"},
	{Group: "traefik.io", Kind: "IngressRoute"},
}

type namespacePolicy struct {
	mode                string
	controllerNamespace string
	inherited           bool
	spec                json.RawMessage
	repositories        []ManagedRepository
	Destinations        []Destination          `json:"destinations"`
	Sources             []string               `json:"sourceRepos"`
	SourceNamespaces    []string               `json:"sourceNamespaces"`
	Allowed             []namedClusterResource `json:"clusterResourceWhitelist"`
	Denied              []namedClusterResource `json:"clusterResourceBlacklist"`
	NamespaceAllowed    []NamespaceResource    `json:"namespaceResourceWhitelist"`
	ProjectClustersOnly bool                   `json:"permitOnlyProjectScopedClusters"`
}

func (c *Client) readNamespacePolicy(
	ctx context.Context, declared *appProjectWire,
) (namespacePolicy, error) {
	var policy namespacePolicy
	var result struct {
		Project        appProjectWire      `json:"project"`
		GlobalProjects []struct{}          `json:"globalProjects"`
		Clusters       []struct{}          `json:"clusters"`
		Repositories   []ManagedRepository `json:"repositories"`
	}
	u := c.appProjectURL().JoinPath(c.config.Project, "detailed")
	if err := c.requestURL(ctx, http.MethodGet, u, nil, &result); err != nil {
		return policy, err
	}
	if result.Project.Metadata.Name != c.config.Project ||
		json.Unmarshal(result.Project.Spec, &policy) != nil {
		return policy, ErrChanged
	}
	policy.mode = result.Project.Metadata.Annotations[managedNamespaceAnnotation]
	policy.controllerNamespace = result.Project.Metadata.Namespace
	policy.inherited = len(result.GlobalProjects) != 0 ||
		len(result.Clusters) != 0 || policy.ProjectClustersOnly
	policy.spec = result.Project.Spec
	policy.repositories = result.Repositories
	if declared != nil && !policy.matchesDeclared(*declared) {
		return policy, ErrChanged
	}
	return policy, nil
}

func (p namespacePolicy) matchesDeclared(project appProjectWire) bool {
	if p.mode != project.Metadata.Annotations[managedNamespaceAnnotation] {
		return false
	}
	if p.mode != namespaceSharedTargets {
		return true
	}
	// The detailed endpoint serves effective scope from an informer cache.
	// Confirm it still agrees with the direct AppProject read.
	effective, err := namespacePolicyFingerprint(p.spec, "")
	declared, readErr := namespacePolicyFingerprint(project.Spec, "")
	return err == nil && readErr == nil && effective == declared
}

func (p namespacePolicy) checkPackageTarget(
	target Destination,
	source string,
) error {
	// Leave glob and inherited policy evaluation to ArgoCD.
	if p.inherited {
		return nil
	}
	if p.literalDestinations() && !slices.Contains(p.Destinations, target) {
		return &FieldError{
			Field:   "app_project",
			Message: "Allow this environment's cluster and workload namespace in the ArgoCD AppProject.",
		}
	}
	if p.mode == namespaceSharedTargets && p.literalSources() &&
		!p.includesSource(source) {
		return &FieldError{
			Field:   "app_project",
			Message: "Allow this environment's private chart source in the ArgoCD AppProject.",
		}
	}
	return nil
}

func (p namespacePolicy) checkApplicationNamespace(
	namespace string,
) (bool, error) {
	if namespace == p.controllerNamespace ||
		slices.Contains(p.SourceNamespaces, namespace) {
		return true, nil
	}
	if p.inherited ||
		slices.ContainsFunc(p.SourceNamespaces, func(value string) bool {
			return !validNamespace(value)
		}) {
		return false, nil
	}
	return false, &FieldError{
		Field:   "application_namespace",
		Message: "Allow the Application's resource namespace in the ArgoCD AppProject.",
	}
}

func (p namespacePolicy) namespaceScope(
	target Destination, source, appNamespace string,
) (string, error) {
	if p.inherited {
		return "", ErrChanged
	}
	if p.mode == namespaceSingleTarget &&
		slices.Equal(p.Destinations, []Destination{target}) &&
		slices.Equal(
			p.Allowed,
			[]namedClusterResource{{Kind: "Namespace", Name: target.Namespace}},
		) {
		return "", nil
	}
	if p.mode != namespaceSharedTargets || !p.literalDestinations() ||
		!slices.Contains(p.Destinations, target) || !p.literalSources() ||
		!p.includesSource(source) || !p.safeNamespaceRules(appNamespace) {
		return "", ErrChanged
	}
	return namespacePolicyFingerprint(p.spec, target.Server)
}

func namespacePolicyFingerprint(
	raw json.RawMessage,
	server string,
) (string, error) {
	var spec map[string]json.RawMessage
	if err := json.Unmarshal(raw, &spec); err != nil {
		return "", ErrChanged
	}
	if rawRoles, ok := spec["roles"]; ok {
		var roles []map[string]json.RawMessage
		if err := json.Unmarshal(rawRoles, &roles); err != nil {
			return "", ErrChanged
		}
		// ArgoCD copies token metadata into role records on reads.
		for _, role := range roles {
			delete(role, "jwtTokens")
		}
		spec["roles"], _ = json.Marshal(roles)
	}
	normalized, _ := json.Marshal(spec)
	digest, err := specFingerprint(normalized)
	if err != nil {
		return "", err
	}
	return Digest([]byte(digest + "\x00" + server)), nil
}

func (p namespacePolicy) literalDestinations() bool {
	for _, destination := range p.Destinations {
		server := registeredCluster{
			Name:   "destination",
			Server: destination.Server,
		}
		if destination.Name != "" || !server.valid() ||
			strings.ContainsAny(destination.Server, "*?![]{}\\") ||
			!validNamespace(destination.Namespace) {
			return false
		}
	}
	return true
}

func (p namespacePolicy) literalSources() bool {
	for _, source := range p.Sources {
		endpoint, err := url.Parse(source)
		if err != nil || endpoint.Scheme != "https" ||
			endpoint.Hostname() == "" ||
			endpoint.User != nil ||
			endpoint.Fragment != "" ||
			strings.ContainsAny(source, "*?![]{}\\") {
			return false
		}
	}
	return true
}

func (p namespacePolicy) includesSource(source string) bool {
	normalized := strings.TrimSuffix(strings.ToLower(source), ".git")
	return slices.ContainsFunc(p.Sources, func(candidate string) bool {
		return strings.TrimSuffix(
			strings.ToLower(candidate),
			".git",
		) == normalized
	})
}

func (p namespacePolicy) allowsWorkloadNamespace(namespace string) bool {
	return slices.Contains(p.Allowed, namedClusterResource{
		Kind: "Namespace", Name: namespace,
	})
}

func (p namespacePolicy) safeNamespaceRules(appNamespace string) bool {
	namespaces := make(map[string]struct{}, len(p.Destinations))
	for _, destination := range p.Destinations {
		namespace := destination.Namespace
		if namespace == DefaultApplicationNamespace ||
			namespace == appNamespace ||
			namespace == p.controllerNamespace ||
			strings.HasPrefix(namespace, "kube-") {
			return false
		}
		namespaces[namespace] = struct{}{}
	}
	for _, resource := range p.Allowed {
		if resource == allClusterKinds && len(p.Denied) == 0 {
			continue
		}
		_, ok := namespaces[resource.Name]
		if resource.Group != "" || resource.Kind != "Namespace" || !ok {
			return false
		}
	}
	if len(p.Allowed) == 0 {
		return slices.Equal(p.Denied, []namedClusterResource{{
			Group: "*", Kind: "*",
		}})
	}
	return len(p.Denied) == 0 || slices.Equal(p.Denied, []namedClusterResource{{
		Kind: "Namespace", Name: "kube-*",
	}})
}

func (c *Client) hasNamedClusterRestrictions(
	ctx context.Context,
) (bool, error) {
	var version struct {
		Version string `json:"Version"`
	}
	u, _ := url.Parse(c.config.URL)
	err := c.requestURL(
		ctx,
		http.MethodGet,
		u.JoinPath("api", "version"),
		nil,
		&version,
	)
	if errors.Is(err, ErrMissing) || errors.Is(err, ErrDenied) {
		return false, nil
	}
	return semver.Compare(version.Version, "v3.3.0") >= 0, err
}

func (c *Client) plannedAppProject(
	definition ManagedDefinition,
) (appProjectWire, error) {
	var project appProjectWire
	planned := definition.AppProject
	destination := definition.Destination
	if planned == nil || planned.Name != c.config.Project ||
		planned.Name == "default" || !validNamespace(planned.ControllerNamespace) ||
		(destination.Server != "" && destination.Server != planned.Server) {
		return project, ErrInvalid
	}
	if _, err := c.ManagedSpec(definition); err != nil {
		return project, err
	}
	server := registeredCluster{Name: "planned", Server: planned.Server}
	if !server.valid() ||
		strings.ContainsAny(
			planned.Server+definition.RepositoryURL,
			"*?![]{}\\",
		) ||
		destination.Namespace == DefaultApplicationNamespace ||
		destination.Namespace == c.config.AppNamespace ||
		destination.Namespace == planned.ControllerNamespace ||
		strings.HasPrefix(destination.Namespace, "kube-") {
		return project, &FieldError{
			Field:   "app_project",
			Message: "Use an existing AppProject for this cluster, chart URL, or workload namespace.",
		}
	}
	project.Metadata.Name = planned.Name
	project.Metadata.Namespace = planned.ControllerNamespace
	project.Metadata.Annotations = map[string]string{
		managedOwnerAnnotation: definition.Owner,
	}
	spec := map[string]any{
		"sourceRepos":      []string{definition.RepositoryURL},
		"sourceNamespaces": []string{c.config.AppNamespace},
		"destinations": []map[string]string{{
			"server": planned.Server, "namespace": destination.Namespace,
		}},
		"clusterResourceBlacklist": []map[string]string{
			{"group": "*", "kind": "*"},
		},
		"namespaceResourceWhitelist": packageNamespaceResources,
	}
	if definition.NamespaceServer == planned.Server {
		project.Metadata.Annotations[managedNamespaceAnnotation] = namespaceSingleTarget
		spec["clusterResourceWhitelist"] = []map[string]string{
			{"group": "", "kind": "Namespace", "name": destination.Namespace},
		}
		// Deny Namespace if a stale CRD drops the name from both rules.
		spec["clusterResourceBlacklist"] = []map[string]string{
			{"group": "", "kind": "Namespace", "name": "kube-*"},
		}
	}
	if definition.AllResourceKinds {
		project.Metadata.Annotations[managedNamespaceAnnotation] = namespaceSharedTargets
		spec["namespaceResourceWhitelist"] = []NamespaceResource{allKinds}
		// Keep exact Namespace entries as the record of automatic creation.
		allowed := []namedClusterResource{allClusterKinds}
		if definition.NamespaceServer == planned.Server {
			allowed = append(
				allowed,
				namedClusterResource{
					Kind: "Namespace",
					Name: destination.Namespace,
				},
			)
		}
		spec["clusterResourceWhitelist"] = allowed
		delete(spec, "clusterResourceBlacklist")
	}
	project.Spec, _ = json.Marshal(spec)
	return project, nil
}

// CreateAppProject uses create-only ArgoCD semantics. Its caller records write
// intent before sending the request.
func (c *Client) CreateAppProject(
	ctx context.Context, definition ManagedDefinition, operation string,
) (string, error) {
	planned, err := c.plannedAppProject(definition)
	if err != nil {
		return "", err
	}
	if operation == "" {
		return "", ErrInvalid
	}
	planned.Metadata.Annotations[managedOperationAnnotation] = operation
	var current appProjectWire
	err = c.requestURL(
		ctx, http.MethodPost, c.appProjectURL(),
		map[string]any{"project": planned, "upsert": false}, &current,
	)
	if err != nil {
		return "", err
	}
	return current.Metadata.UID, confirmAppProject(current, planned)
}

func (c *Client) CheckAppProjectSetup(
	ctx context.Context, definition ManagedDefinition,
) error {
	planned := definition.AppProject
	if planned == nil {
		return ErrInvalid
	}
	namespace, err := c.controllerNamespace(ctx)
	if err != nil {
		return err
	}
	server, err := c.packageClusterServer(ctx, definition.Destination)
	if err != nil {
		return err
	}
	if namespace != planned.ControllerNamespace || server != planned.Server {
		return ErrChanged
	}
	return c.checkPlannedNamespaceCreation(ctx, definition, Destination{
		Server: server, Namespace: definition.Destination.Namespace,
	})
}

func (c *Client) ConfirmAppProject(
	ctx context.Context, definition ManagedDefinition, operation string,
) (string, error) {
	if operation == "" {
		return "", ErrInvalid
	}
	planned, err := c.plannedAppProject(definition)
	if err != nil {
		return "", err
	}
	planned.Metadata.Annotations[managedOperationAnnotation] = operation
	current, err := c.readAppProject(ctx)
	if err != nil {
		return "", err
	}
	return current.Metadata.UID, confirmAppProject(current, planned)
}

func confirmAppProject(current, planned appProjectWire) error {
	want, _ := specFingerprint(planned.Spec)
	got, err := specFingerprint(current.Spec)
	if err != nil || got != want ||
		current.Metadata.Name != planned.Metadata.Name ||
		current.Metadata.Namespace != planned.Metadata.Namespace ||
		current.Metadata.Annotations[managedOperationAnnotation] !=
			planned.Metadata.Annotations[managedOperationAnnotation] ||
		current.Metadata.Annotations[managedOwnerAnnotation] !=
			planned.Metadata.Annotations[managedOwnerAnnotation] {
		return ErrChanged
	}
	return nil
}
