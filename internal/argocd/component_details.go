package argocd

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"time"
)

var ErrComponentMissing = errors.New(
	"component unavailable in the linked Application",
)

type ComponentKey struct {
	Group string
	Kind  string
	Name  string
}

// swagger:model ArgoComponentDetails
type ComponentDetails struct {
	Resource            Resource              `json:"resource"`
	APIVersion          string                `json:"api_version"`
	CreatedAt           time.Time             `json:"created_at"`
	Fields              []Info                `json:"fields,omitempty"`
	Keys                []string              `json:"keys,omitempty"`
	Ports               []ComponentPort       `json:"ports,omitempty"`
	Containers          []DeploymentContainer `json:"containers,omitempty"`
	Pods                []DeploymentPod       `json:"pods,omitempty"`
	Conditions          []DeploymentCondition `json:"conditions,omitempty"`
	Children            []Resource            `json:"children,omitempty"`
	ChildrenUnavailable bool                  `json:"children_unavailable"`
	Truncated           bool                  `json:"truncated"`
	Deployment          *DeploymentDetails    `json:"deployment,omitempty"`
}

type ComponentPort struct {
	Name       string `json:"name"`
	Protocol   string `json:"protocol"`
	TargetPort string `json:"target_port"`
	Port       int    `json:"port"`
	NodePort   int    `json:"node_port"`
}

var componentKind = regexp.MustCompile(
	`^[A-Za-z]([-A-Za-z0-9]{0,61}[A-Za-z0-9])?$`,
)

func (key ComponentKey) valid() bool {
	if !validResourceName(key.Name) || !componentKind.MatchString(key.Kind) ||
		len(key.Group) > 253 {
		return false
	}
	if key.Group != "" {
		for label := range strings.SplitSeq(key.Group, ".") {
			if !dnsLabel.MatchString(label) {
				return false
			}
		}
	}
	return true
}

func (a Application) ComponentResource(key ComponentKey) (Resource, bool) {
	if !key.valid() {
		return Resource{}, false
	}
	i := slices.IndexFunc(a.Resources, func(resource Resource) bool {
		return resource.Group == key.Group && resource.Kind == key.Kind &&
			resource.Name == key.Name && resource.Namespace == a.Destination.Namespace
	})
	if i < 0 {
		return Resource{}, false
	}
	return a.Resources[i], true
}

func componentVersion(value string) string {
	if validNamespace(value) {
		return value
	}
	return ""
}

func (c *Client) ReadComponent(
	ctx context.Context, app Application, key ComponentKey,
) (ComponentDetails, error) {
	var result ComponentDetails
	resource, ok := app.ComponentResource(key)
	if !ok {
		return result, ErrComponentMissing
	}
	result.Resource = resource
	if resource.Group == "apps" && resource.Kind == "Deployment" {
		deployment, err := c.ReadDeployment(ctx, app, key.Name)
		if err != nil {
			return result, err
		}
		result.Deployment = &deployment
		result.APIVersion, result.CreatedAt = "apps/v1", deployment.CreatedAt
		return result, nil
	}
	manifest, err := c.readComponentManifest(ctx, resource, resource.Version)
	if err != nil {
		return result, err
	}
	uid, err := projectComponentIdentity(&result, manifest)
	if err != nil {
		return result, err
	}
	if err := projectComponentSpec(&result, manifest); err != nil {
		return result, err
	}
	if err := c.readComponentChildren(ctx, &result, uid); err != nil {
		return ComponentDetails{}, err
	}
	return result, nil
}

func (c *Client) readComponentManifest(
	ctx context.Context, resource Resource, version string,
) ([]byte, error) {
	var reply struct {
		Manifest string `json:"manifest"`
	}
	err := c.request(ctx, http.MethodGet, "resource", url.Values{
		"group": {
			resource.Group,
		}, "version": {version}, "kind": {resource.Kind},
		"namespace": {resource.Namespace}, "resourceName": {resource.Name},
	}, nil, &reply)
	// ArgoCD reports InvalidArgument if a resource leaves its tree.
	if errors.Is(err, ErrMissing) || errors.Is(err, ErrPolicy) {
		return nil, ErrComponentMissing
	}
	return []byte(reply.Manifest), err
}

func projectComponentIdentity(
	result *ComponentDetails,
	manifest []byte,
) (string, error) {
	var live struct {
		APIVersion string `json:"apiVersion"`
		Kind       string `json:"kind"`
		Metadata   struct {
			Name      string    `json:"name"`
			Namespace string    `json:"namespace"`
			UID       string    `json:"uid"`
			CreatedAt time.Time `json:"creationTimestamp"`
		} `json:"metadata"`
	}
	resource := result.Resource
	if json.Unmarshal(manifest, &live) != nil || live.Kind != resource.Kind ||
		live.Metadata.Name != resource.Name ||
		live.Metadata.Namespace != resource.Namespace || !validUID(live.Metadata.UID) {
		return "", ErrUnavailable
	}
	version, ok := strings.CutPrefix(live.APIVersion, resource.Group+"/")
	if resource.Group == "" {
		version, ok = live.APIVersion, true
	}
	if !ok || componentVersion(version) == "" ||
		(resource.Version != "" && version != resource.Version) {
		return "", ErrUnavailable
	}
	result.APIVersion, result.CreatedAt = live.APIVersion, live.Metadata.CreatedAt
	return live.Metadata.UID, nil
}

func sortResourceNodes(nodes []workloadNode) {
	slices.SortFunc(nodes, func(a, b workloadNode) int {
		return cmp.Or(
			strings.Compare(a.Kind, b.Kind),
			strings.Compare(a.Group, b.Group),
			strings.Compare(a.Name, b.Name),
		)
	})
}

func (c *Client) readComponentChildren(
	ctx context.Context, result *ComponentDetails, uid string,
) error {
	root := componentRef(result.Resource, uid)
	nodes, err := c.readComponentTree(ctx, root)
	if errors.Is(err, ErrChanged) {
		return err
	}
	if err != nil {
		result.ChildrenUnavailable = true
		return nil
	}
	sortResourceNodes(nodes)
	seen := map[ComponentKey]bool{}
	for _, node := range nodes {
		key := ComponentKey{Group: node.Group, Kind: node.Kind, Name: node.Name}
		if seen[key] || !key.valid() ||
			!validWorkloadNode(node, root.Namespace) ||
			!ownsWorkloadNode(root, node) {
			continue
		}
		if len(seen) == 100 {
			result.Truncated = true
			break
		}
		seen[key] = true
		if key.Group == "" && key.Kind == "Pod" {
			result.Pods = append(result.Pods, projectDeploymentPod(node, ""))
			continue
		}
		result.Children = append(result.Children, Resource{
			Group: node.Group, Kind: node.Kind, Name: node.Name,
			Namespace: node.Namespace, Health: healthStatus(node.Health.Status),
		})
	}
	return nil
}
