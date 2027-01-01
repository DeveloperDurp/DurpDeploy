package argocd

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
)

const appProjectUpdateAnnotation = "durpdeploy.io/policy-operation"

type ManagedAppProjectUpdate struct {
	Name                  string              `json:"name"`
	UID                   string              `json:"uid"`
	ResourceVersion       string              `json:"resource_version"`
	Owner                 string              `json:"owner"`
	Creation              string              `json:"creation"`
	BeforeScope           string              `json:"before_scope"`
	Server                string              `json:"server,omitempty"`
	RepositoryURL         string              `json:"repository_url,omitempty"`
	ClusterServers        []string            `json:"cluster_servers,omitempty"`
	AddDestination        bool                `json:"add_destination,omitempty"`
	AddNamespace          bool                `json:"add_namespace,omitempty"`
	AddNamespaceResources []NamespaceResource `json:"add_namespace_resources,omitempty"`
}

func (definition ManagedDefinition) AppProjectUpdateName() string {
	if definition.AppProjectUpdate == nil {
		return ""
	}
	return definition.AppProjectUpdate.Name
}

// AppProjectUpdateAddsTarget reports whether an AppProject update adds a
// destination, source repository, or namespace rule.
func (definition ManagedDefinition) AppProjectUpdateAddsTarget() bool {
	update := definition.AppProjectUpdate
	return update != nil && (update.AddDestination || update.AddNamespace ||
		update.RepositoryURL != "" || len(update.ClusterServers) > 0)
}

const AllResourceKindsLabel = "All namespaced and cluster-scoped resources (*/*)"

// AppProjectUpdateResourceKinds describes grants in a frozen creation or update.
func (definition ManagedDefinition) AppProjectUpdateResourceKinds() []string {
	if definition.AllResourceKinds {
		return []string{AllResourceKindsLabel}
	}
	if definition.AppProjectUpdate == nil ||
		len(definition.AppProjectUpdate.AddNamespaceResources) == 0 {
		return nil
	}
	kinds := make(
		[]string,
		0,
		len(definition.AppProjectUpdate.AddNamespaceResources),
	)
	for _, resource := range definition.AppProjectUpdate.AddNamespaceResources {
		if resource.Group == "" {
			kinds = append(kinds, resource.Kind)
		} else {
			kinds = append(kinds, resource.Group+"/"+resource.Kind)
		}
	}
	return kinds
}

func (definition ManagedDefinition) PackageConfigScope() string {
	scope := definition.NamespaceScope
	if definition.AllResourceKinds {
		scope = "all-resource-kinds-v1\x00" + scope
	}
	if definition.AppProjectUpdate != nil {
		switch {
		case len(definition.AppProjectUpdate.AddNamespaceResources) > 0:
			scope = "app-project-update-v4\x00" + scope
		case definition.AppProjectUpdate.Server == "":
			scope = "app-project-update-v2\x00" + scope
		default:
			scope = "app-project-update-v3\x00" + scope
		}
	}
	if definition.ReplacesUID != "" {
		// Older workers must reject plans that can change the bound UID.
		scope = "replace-application\x00" + definition.ReplacesUID + "\x00" + scope
	}
	if definition.Preflight {
		scope = "prerequisites-v1\x00" + scope
	}
	if definition.AppProjectReadRequired {
		scope = "app-project-read-v1\x00" + scope
	}
	return scope
}

func (c *Client) planAppProjectUpdate(
	ctx context.Context,
	definition *ManagedDefinition,
	project appProjectWire,
	policy namespacePolicy,
	target Destination,
	createdByProject func(owner, operation, namespace, uid string) (bool, error),
) (bool, error) {
	annotations := project.Metadata.Annotations
	owner, operation := annotations[managedOwnerAnnotation],
		annotations[managedOperationAnnotation]
	if createdByProject == nil || owner == "" || operation == "" ||
		project.Metadata.UID == "" || project.Metadata.Version == "" ||
		project.Metadata.Namespace != policy.controllerNamespace ||
		policy.inherited || !policy.literalDestinations() ||
		!policy.literalSources() ||
		!policy.safeNamespaceRules(c.config.AppNamespace) {
		return false, nil
	}
	effective, err := namespacePolicyFingerprint(policy.spec, target.Server)
	if err != nil {
		return false, err
	}
	before, err := namespacePolicyFingerprint(project.Spec, target.Server)
	if err != nil {
		return false, err
	}
	if before != effective {
		return false, ErrChanged
	}
	owned, err := createdByProject(
		owner, operation, project.Metadata.Namespace, project.Metadata.UID,
	)
	if err != nil || !owned {
		return false, err
	}
	definition.AppProjectReadRequired = true
	policy.spec = project.Spec
	var createNamespace bool
	namespaceAllowed := policy.allowsWorkloadNamespace(target.Namespace)
	// Extend an existing Namespace policy only for a new destination.
	if namespaceAllowed ||
		(policy.hasNamespaceRules() && !slices.Contains(policy.Destinations, target)) {
		createNamespace, err = c.planNamespaceCreation(ctx, target)
		if err != nil {
			return false, err
		}
	}
	addClusterKinds := !slices.Contains(policy.Allowed, allClusterKinds)
	all := addClusterKinds ||
		(len(policy.NamespaceAllowed) > 0 && !slices.Contains(policy.NamespaceAllowed, allKinds))
	update := ManagedAppProjectUpdate{
		Name: project.Metadata.Name, UID: project.Metadata.UID,
		ResourceVersion: project.Metadata.Version,
		Owner:           owner, Creation: operation, BeforeScope: before,
		Server:         target.Server,
		AddDestination: !slices.Contains(policy.Destinations, target),
		AddNamespace:   createNamespace && !namespaceAllowed,
	}
	update.setPermissionObjects(
		policy,
		target,
		definition.RepositoryURL,
		addClusterKinds,
	)
	next, changed, err := extendAppProjectPolicy(
		policy,
		target,
		definition.RepositoryURL,
		update.AddNamespace,
		update.AddNamespaceResources,
		all,
	)
	if err != nil || !changed {
		return false, err
	}
	if c.config.AppNamespace != policy.controllerNamespace &&
		!slices.Contains(policy.SourceNamespaces, c.config.AppNamespace) {
		return false, &FieldError{
			Field:   "app_project",
			Message: "Allow this Application namespace in the ArgoCD AppProject.",
		}
	}
	scope, err := next.namespaceScope(
		target, definition.RepositoryURL, c.config.AppNamespace,
	)
	if err != nil {
		return false, &FieldError{
			Field: "app_project", Message: "The AppProject cannot authorize this workload namespace.",
		}
	}
	definition.NamespaceScope = scope
	if createNamespace {
		definition.NamespaceServer = target.Server
	}
	definition.AppProjectUpdate = &update
	definition.AllResourceKinds = all
	return true, nil
}

func (c *Client) planNamespaceCreation(
	ctx context.Context, target Destination,
) (bool, error) {
	if !c.clusterPermitsNamespaceCreation(ctx, target) {
		return false, nil
	}
	return c.hasNamedClusterRestrictions(ctx)
}

func (c *Client) checkPlannedNamespaceCreation(
	ctx context.Context, definition ManagedDefinition, target Destination,
) error {
	if definition.NamespaceServer == "" {
		return nil
	}
	createNamespace, err := c.planNamespaceCreation(ctx, target)
	if err != nil {
		return err
	}
	if !createNamespace || definition.NamespaceServer != target.Server {
		return &FieldError{
			Field:   "destination_namespace",
			Message: "ArgoCD can no longer support the reviewed Namespace rule. Prepare a new deployment.",
		}
	}
	return nil
}

func (update *ManagedAppProjectUpdate) setPermissionObjects(
	policy namespacePolicy,
	target Destination,
	source string,
	addClusterKinds bool,
) {
	if !slices.Contains(policy.Sources, source) {
		update.RepositoryURL = source
	}
	clusterRulesChanged := update.AddNamespace || addClusterKinds
	for _, destination := range policy.Destinations {
		if destination.Server == target.Server && !clusterRulesChanged {
			return
		}
		if clusterRulesChanged {
			update.ClusterServers = append(
				update.ClusterServers,
				destination.Server,
			)
		}
	}
	update.ClusterServers = append(update.ClusterServers, target.Server)
	slices.Sort(update.ClusterServers)
	update.ClusterServers = slices.Compact(update.ClusterServers)
}

func (p namespacePolicy) hasNamespaceRules() bool {
	return slices.ContainsFunc(p.Allowed, func(r namedClusterResource) bool {
		return r.Kind == "Namespace"
	})
}

func validPackageNamespaceResources(items []NamespaceResource) bool {
	for _, item := range items {
		if !slices.Contains(packageNamespaceResources, item) {
			return false
		}
	}
	return true
}

func extendAppProjectPolicy(
	policy namespacePolicy, destination Destination, source string,
	addNamespace bool, addNamespaceResources []NamespaceResource, all bool,
) (namespacePolicy, bool, error) {
	policy.mode = namespaceSharedTargets
	addDestination := !slices.Contains(policy.Destinations, destination)
	addSource := !slices.Contains(policy.Sources, source)
	var missing []NamespaceResource
	for _, resource := range addNamespaceResources {
		if !slices.Contains(policy.NamespaceAllowed, resource) &&
			!slices.Contains(missing, resource) {
			missing = append(missing, resource)
		}
	}
	if !addDestination && !addSource && !addNamespace && len(missing) == 0 &&
		!all {
		return policy, false, nil
	}
	var spec map[string]json.RawMessage
	if err := json.Unmarshal(policy.spec, &spec); err != nil {
		return policy, false, ErrChanged
	}
	if addDestination {
		policy.Destinations = append(policy.Destinations, destination)
		var destinations []json.RawMessage
		if raw, ok := spec["destinations"]; ok &&
			json.Unmarshal(raw, &destinations) != nil {
			return policy, false, ErrChanged
		}
		entry, _ := json.Marshal(map[string]string{
			"server": destination.Server, "namespace": destination.Namespace,
		})
		spec["destinations"], _ = json.Marshal(append(destinations, entry))
	}
	if addSource {
		policy.Sources = append(policy.Sources, source)
		spec["sourceRepos"], _ = json.Marshal(policy.Sources)
	}
	if addNamespace {
		if len(policy.Allowed) == 0 {
			// An exact whitelist replaces the previous denial of all cluster resources.
			policy.Denied = []namedClusterResource{
				{Kind: "Namespace", Name: "kube-*"},
			}
			spec["clusterResourceBlacklist"], _ = json.Marshal(policy.Denied)
		}
		policy.Allowed = append(policy.Allowed, namedClusterResource{
			Kind: "Namespace", Name: destination.Namespace,
		})
		spec["clusterResourceWhitelist"], _ = json.Marshal(policy.Allowed)
	}
	if all {
		if !slices.Contains(policy.Allowed, allClusterKinds) {
			policy.Allowed = append(policy.Allowed, allClusterKinds)
		}
		policy.Denied = nil
		delete(spec, "clusterResourceBlacklist")
		spec["clusterResourceWhitelist"], _ = json.Marshal(policy.Allowed)
		if len(policy.NamespaceAllowed) > 0 &&
			!slices.Contains(policy.NamespaceAllowed, allKinds) {
			missing = append(missing, allKinds)
		}
	}
	if len(missing) > 0 {
		policy.NamespaceAllowed = append(policy.NamespaceAllowed, missing...)
		spec["namespaceResourceWhitelist"], _ = json.Marshal(
			policy.NamespaceAllowed,
		)
	}
	policy.spec, _ = json.Marshal(spec)
	return policy, true, nil
}

func (c *Client) readOwnedProject(
	ctx context.Context, update *ManagedAppProjectUpdate,
) (appProjectWire, error) {
	project, err := c.readAppProject(ctx)
	if err != nil {
		return project, err
	}
	annotations := project.Metadata.Annotations
	if project.Metadata.Name != update.Name ||
		project.Metadata.UID != update.UID ||
		annotations[managedOwnerAnnotation] != update.Owner ||
		annotations[managedOperationAnnotation] != update.Creation {
		return project, ErrChanged
	}
	return project, nil
}

func (c *Client) UpdateManagedAppProject(
	ctx context.Context, next json.RawMessage,
) error {
	var current appProjectWire
	u := c.appProjectURL().JoinPath(c.config.Project)
	return c.requestURL(
		ctx, http.MethodPut, u, map[string]any{"project": next}, &current,
	)
}

func (c *Client) PrepareAppProjectUpdate(
	ctx context.Context, definition ManagedDefinition, operation string,
) (json.RawMessage, error) {
	update := definition.AppProjectUpdate
	if update == nil || operation == "" || definition.NamespaceScope == "" ||
		!validPackageNamespaceResources(update.AddNamespaceResources) {
		return nil, ErrInvalid
	}
	serverReviewed, addNamespace := update.Server, update.AddNamespace
	if serverReviewed == "" {
		// Older approvals always locked an enabled Namespace rule.
		serverReviewed, addNamespace = definition.NamespaceServer, true
	}
	project, err := c.readOwnedProject(ctx, update)
	if err != nil {
		return nil, err
	}
	if project.Metadata.Version != update.ResourceVersion {
		return nil, ErrChanged
	}
	policy, err := c.readNamespacePolicy(ctx, &project)
	if err != nil {
		return nil, err
	}
	server, err := c.packageClusterServer(ctx, definition.Destination)
	if err != nil {
		return nil, err
	}
	direct, err := namespacePolicyFingerprint(project.Spec, server)
	if err != nil || direct != update.BeforeScope || server != serverReviewed {
		return nil, ErrChanged
	}
	effective, err := namespacePolicyFingerprint(policy.spec, server)
	if err != nil || effective != direct || policy.inherited {
		return nil, ErrChanged
	}
	target := Destination{
		Server:    server,
		Namespace: definition.Destination.Namespace,
	}
	if err := c.checkPlannedNamespaceCreation(ctx, definition, target); err != nil {
		return nil, err
	}
	// A legacy approval may add only a source or destination when its Namespace rule exists.
	addNamespace = addNamespace &&
		!policy.allowsWorkloadNamespace(target.Namespace)
	policy.spec = project.Spec
	next, changed, err := extendAppProjectPolicy(
		policy,
		target,
		definition.RepositoryURL,
		addNamespace,
		update.AddNamespaceResources,
		definition.AllResourceKinds,
	)
	if err != nil || !changed {
		return nil, ErrChanged
	}
	scope, err := next.namespaceScope(
		target,
		definition.RepositoryURL,
		c.config.AppNamespace,
	)
	if err != nil || scope != definition.NamespaceScope {
		return nil, ErrChanged
	}
	return appProjectUpdatePayload(project, next.spec, operation)
}

func appProjectUpdatePayload(
	project appProjectWire, spec json.RawMessage, operation string,
) (json.RawMessage, error) {
	var raw, metadata map[string]json.RawMessage
	if err := json.Unmarshal(project.raw, &raw); err != nil {
		return nil, ErrChanged
	}
	if err := json.Unmarshal(raw["metadata"], &metadata); err != nil ||
		metadata == nil {
		return nil, ErrChanged
	}
	project.Metadata.Annotations[managedNamespaceAnnotation] = namespaceSharedTargets
	project.Metadata.Annotations[appProjectUpdateAnnotation] = operation
	metadata["annotations"], _ = json.Marshal(project.Metadata.Annotations)
	raw["metadata"], _ = json.Marshal(metadata)
	raw["spec"] = spec
	return json.Marshal(raw)
}

func (c *Client) ConfirmAppProjectUpdate(
	ctx context.Context, definition ManagedDefinition, operation string,
) error {
	if definition.AppProjectUpdate == nil {
		return ErrInvalid
	}
	project, err := c.readOwnedProject(ctx, definition.AppProjectUpdate)
	if err != nil {
		return err
	}
	if operation == "" ||
		project.Metadata.Annotations[appProjectUpdateAnnotation] != operation {
		return ErrChanged
	}
	// The operation marker confirms the write settled. The next phase
	// verifies the complete reviewed scope before any further cluster write.
	return nil
}
