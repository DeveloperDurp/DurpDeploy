package argocd

// ResourceChild is an observation, outside the managed resource inventory.
// swagger:model ArgoResourceChild
type ResourceChild struct {
	Group    string          `json:"group"`
	Kind     string          `json:"kind"`
	Name     string          `json:"name"`
	Health   string          `json:"health"`
	Status   string          `json:"status,omitempty"`
	Ready    string          `json:"ready,omitempty"`
	Children []ResourceChild `json:"children,omitempty"`
}

type resourceTree []workloadNode

func (ref workloadRef) key() ComponentKey {
	return ComponentKey{Group: ref.Group, Kind: ref.Kind, Name: ref.Name}
}

func (tree resourceTree) index(
	app *Application,
) (map[ComponentKey]workloadRef, map[workloadRef][]int) {
	namespace := app.Destination.Namespace
	sortResourceNodes(tree)
	refs := make(map[ComponentKey]workloadRef)
	children := make(map[workloadRef][]int)
	for i, node := range tree {
		key := node.key()
		if !key.valid() || !validWorkloadNode(node, namespace) {
			continue
		}
		if previous, ok := refs[key]; ok && previous.UID != node.UID {
			// Two incarnations of the same object are ambiguous.
			refs[key] = workloadRef{}
			app.TreeIncomplete = true
			continue
		}
		refs[key] = node.workloadRef
		for _, parent := range node.Parents {
			if parent.Namespace == "" {
				parent.Namespace = namespace
			}
			children[parent] = append(children[parent], i)
		}
	}
	return refs, children
}

func (node workloadNode) resourceChild(owner workloadRef) ResourceChild {
	child := ResourceChild{
		Group: node.Group, Kind: node.Kind, Name: node.Name,
		Health: healthStatus(node.Health.Status),
	}
	if node.Group == "" && node.Kind == "Pod" {
		pod := projectDeploymentPod(node, owner.Name)
		child.Status, child.Ready = pod.Status, pod.Ready
	}
	return child
}

// Attach follows only exact owner references within the destination namespace.
// Reserve all managed roots first so cycles and shared owners cannot duplicate rows.
func (tree resourceTree) Attach(app *Application) {
	refs, children := tree.index(app)
	seen := make(map[ComponentKey]bool)
	for _, root := range app.Resources {
		seen[componentRef(root, "").key()] = true
	}
	var descend func(workloadRef, int) []ResourceChild
	descend = func(owner workloadRef, depth int) []ResourceChild {
		var result []ResourceChild
		for _, i := range children[owner] {
			node := tree[i]
			key := node.key()
			if seen[key] || refs[key] != node.workloadRef {
				continue
			}
			if depth >= 12 {
				app.TreeIncomplete = true
				break
			}
			seen[key] = true
			child := node.resourceChild(owner)
			child.Children = descend(node.workloadRef, depth+1)
			result = append(result, child)
		}
		return result
	}
	for i, root := range app.Resources {
		ref := refs[componentRef(root, "").key()]
		if ref.UID != "" && root.Namespace == app.Destination.Namespace {
			app.Resources[i].Children = descend(ref, 0)
		}
	}
}
