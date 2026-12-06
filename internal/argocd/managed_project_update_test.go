package argocd

import (
	"slices"
	"testing"
)

func TestAppProjectUpdatePermissionObjects(t *testing.T) {
	const (
		first = "https://kubernetes.default.svc"
		other = "https://other.example"
		chart = "https://durpdeploy.example/argocd/sources/private"
	)
	policy := namespacePolicy{
		Destinations: []Destination{
			{Server: first, Namespace: "existing"},
			{Server: first, Namespace: "another"},
		},
	}
	for _, tc := range []struct {
		name         string
		server       string
		addNamespace bool
		wants        []string
	}{
		{name: "existing cluster", server: first},
		{name: "new cluster", server: other, wants: []string{other}},
		{
			name: "namespace rule", server: other, addNamespace: true,
			wants: []string{first, other},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			update := ManagedAppProjectUpdate{AddNamespace: tc.addNamespace}
			update.setPermissionObjects(policy, Destination{
				Server: tc.server, Namespace: "new",
			}, chart)
			if update.RepositoryURL != chart ||
				!slices.Equal(update.ClusterServers, tc.wants) {
				t.Fatalf("unexpected AppProject RBAC objects: %+v", update)
			}
		})
	}
}
