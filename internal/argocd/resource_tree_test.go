package argocd

import (
	"strconv"
	"testing"
)

func TestResourceTreeOwnership(t *testing.T) {
	service := workloadRef{
		Kind:      "Service",
		Namespace: "web",
		Name:      "site",
		UID:       "svc",
	}
	owner := service
	owner.Namespace = ""
	slice := workloadRef{
		Group: "discovery.k8s.io", Kind: "EndpointSlice", Namespace: "web",
		Name: "site-1", UID: "slice",
	}
	other := slice
	other.Name, other.UID = "site-2", "slice-2"
	wrong := owner
	wrong.Namespace = "elsewhere"
	app := Application{
		Identity: Identity{Destination: Destination{Namespace: "web"}},
		Resources: []Resource{
			{Kind: "Service", Namespace: "web", Name: "site"},
		},
	}
	tree := resourceTree{
		{workloadRef: other, Parents: []workloadRef{wrong}},
		{workloadRef: service, Parents: []workloadRef{slice}},
		{workloadRef: slice, Parents: []workloadRef{owner, service}},
		{workloadRef: slice, Parents: []workloadRef{service}},
	}
	tree.Attach(&app)
	children := app.Resources[0].Children
	if app.TreeIncomplete || len(children) != 1 ||
		children[0].Name != slice.Name ||
		len(children[0].Children) != 0 {
		t.Fatalf("unexpected Service tree: %+v", children)
	}
	if _, ok := app.ComponentResource(slice.key()); ok {
		t.Fatal("observed child became a managed component")
	}
	replacement := service
	replacement.UID = "another-service"
	app.Resources[0].Children = nil
	tree = append(tree, workloadNode{workloadRef: replacement})
	tree.Attach(&app)
	if !app.TreeIncomplete || len(app.Resources[0].Children) != 0 {
		t.Fatal("ambiguous parent UID exposed child resources")
	}
}

func TestResourceTreeDepthLimit(t *testing.T) {
	root := workloadRef{
		Kind:      "Custom",
		Namespace: "web",
		Name:      "root",
		UID:       "root",
	}
	app := Application{
		Identity: Identity{Destination: Destination{Namespace: "web"}},
		Resources: []Resource{
			{Kind: root.Kind, Namespace: root.Namespace, Name: root.Name},
		},
	}
	tree := resourceTree{{workloadRef: root}}
	for i := range 20 {
		next := root
		next.Name, next.UID = "child-"+strconv.Itoa(i), "uid-"+strconv.Itoa(i)
		tree = append(
			tree,
			workloadNode{workloadRef: next, Parents: []workloadRef{root}},
		)
		root = next
	}
	tree.Attach(&app)
	depth := 0
	for nodes := app.Resources[0].Children; len(nodes) != 0; nodes = nodes[0].Children {
		depth++
	}
	if !app.TreeIncomplete || depth != 12 {
		t.Fatalf("expected a bounded partial tree, got depth %d", depth)
	}
}
