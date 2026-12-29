package argocd

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"
)

type workloadRef struct {
	Group     string `json:"group"`
	Kind      string `json:"kind"`
	Namespace string `json:"namespace"`
	Name      string `json:"name"`
	UID       string `json:"uid"`
}

type workloadNode struct {
	workloadRef
	Parents   workloadItems[workloadRef] `json:"parentRefs"`
	Info      workloadItems[Info]        `json:"info"`
	CreatedAt time.Time                  `json:"createdAt"`
	Health    struct {
		Status string `json:"status"`
	} `json:"health"`
}

func validUID(uid string) bool {
	return workloadStatus(uid) != ""
}

func (c *Client) readDeploymentPods(
	ctx context.Context, result *DeploymentDetails, uid string,
) error {
	root := componentRef(result.Resource, uid)
	nodes, err := c.readComponentTree(ctx, root)
	if errors.Is(err, ErrChanged) {
		return err
	}
	if err != nil {
		result.PodsUnavailable = true
		return nil
	}
	sets := map[string]workloadRef{}
	for _, node := range nodes {
		if node.Group == "apps" && node.Kind == "ReplicaSet" &&
			validWorkloadNode(
				node,
				root.Namespace,
			) && ownsWorkloadNode(root, node) {
			sets[node.UID] = node.workloadRef
		}
	}
	result.Pods = ownedDeploymentPods(nodes, sets, root.Namespace)
	result.PodsUnavailable = len(result.Pods) == 0 && result.Replicas > 0
	if len(result.Pods) > 100 {
		result.Pods = result.Pods[:100]
		result.PodsTruncated = true
	}
	return nil
}

func componentRef(resource Resource, uid string) workloadRef {
	return workloadRef{
		Group: resource.Group, Kind: resource.Kind, Namespace: resource.Namespace,
		Name: resource.Name, UID: uid,
	}
}

func (c *Client) readComponentTree(
	ctx context.Context, root workloadRef,
) ([]workloadNode, error) {
	nodes, err := c.ReadResourceTree(ctx)
	if err != nil {
		return nil, err
	}
	found := false
	for _, node := range nodes {
		if node.Namespace == root.Namespace && node.Group == root.Group &&
			node.Kind == root.Kind && node.Name == root.Name {
			if node.UID != root.UID {
				return nil, ErrChanged
			}
			found = true
		}
	}
	if !found {
		return nil, ErrChanged
	}
	return nodes, nil
}

func (c *Client) ReadResourceTree(ctx context.Context) (resourceTree, error) {
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	var tree *struct {
		Nodes json.RawMessage `json:"nodes"`
	}
	err := c.request(
		ctx,
		http.MethodGet,
		"resource-tree",
		url.Values{},
		nil,
		&tree,
	)
	if err != nil || tree == nil {
		return nil, ErrUnavailable
	}
	// ArgoCD omits nodes when the resource tree is empty.
	if len(tree.Nodes) == 0 {
		return nil, ErrChanged
	}
	nodes, truncated, err := decodeWorkloadItems[workloadNode](tree.Nodes, 4096)
	if err != nil || truncated {
		return nil, ErrUnavailable
	}
	return nodes, nil
}

// Bound typed allocation independently of the ArgoCD response byte limit.
type workloadItems[T any] []T

func (items *workloadItems[T]) UnmarshalJSON(data []byte) error {
	values, _, err := decodeWorkloadItems[T](data, 64)
	*items = values
	return err
}

func decodeWorkloadItems[T any](data []byte, limit int) ([]T, bool, error) {
	if bytes.Equal(data, []byte("null")) {
		return nil, false, nil
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	token, err := decoder.Token()
	if err != nil || token != json.Delim('[') {
		return nil, false, ErrUnavailable
	}
	var values []T
	for decoder.More() {
		if len(values) == limit {
			return values, true, nil
		}
		var value T
		if err := decoder.Decode(&value); err != nil {
			return nil, false, ErrUnavailable
		}
		values = append(values, value)
	}
	if _, err := decoder.Token(); err != nil {
		return nil, false, ErrUnavailable
	}
	return values, false, nil
}
func ownsWorkloadNode(owner workloadRef, node workloadNode) bool {
	return slices.ContainsFunc(node.Parents, func(parent workloadRef) bool {
		return matchesWorkloadOwner(owner, parent)
	})
}

func matchesWorkloadOwner(owner, parent workloadRef) bool {
	return parent.UID == owner.UID && parent.Name == owner.Name &&
		parent.Group == owner.Group && parent.Kind == owner.Kind &&
		(parent.Namespace == "" || parent.Namespace == owner.Namespace)
}

func validWorkloadNode(node workloadNode, namespace string) bool {
	return node.Namespace == namespace && validResourceName(node.Name) &&
		validUID(node.UID)
}

func ownedDeploymentPods(
	nodes []workloadNode, sets map[string]workloadRef, namespace string,
) []DeploymentPod {
	pods := []DeploymentPod{}
	seen := map[string]bool{}
	for _, node := range nodes {
		if node.Kind != "Pod" || node.Group != "" || seen[node.Name] ||
			!validWorkloadNode(node, namespace) {
			continue
		}
		for _, parent := range node.Parents {
			if set, ok := sets[parent.UID]; ok &&
				matchesWorkloadOwner(set, parent) {
				pods = append(pods, projectDeploymentPod(node, set.Name))
				seen[node.Name] = true
				break
			}
		}
	}
	slices.SortFunc(pods, func(left, right DeploymentPod) int {
		return strings.Compare(left.Name, right.Name)
	})
	return pods
}

func projectDeploymentPod(node workloadNode, set string) DeploymentPod {
	pod := DeploymentPod{
		Name: node.Name, ReplicaSet: set, Health: healthStatus(node.Health.Status),
		CreatedAt: node.CreatedAt,
	}
	for _, item := range node.Info {
		switch item.Name {
		case "Status Reason":
			pod.Status = workloadStatus(item.Value)
		case "Containers":
			pod.Ready = readyContainers(item.Value)
		case "Restart Count":
			if count, err := strconv.Atoi(item.Value); err == nil &&
				count >= 0 {
				pod.Restarts = &count
			}
		}
	}
	// ArgoCD omits a zero restart count when it reports container readiness.
	if pod.Ready != "" && pod.Restarts == nil {
		pod.Restarts = new(int)
	}
	return pod
}

func readyContainers(value string) string {
	ready, total, ok := strings.Cut(value, "/")
	if !ok || len(value) > 21 {
		return ""
	}
	readyCount, readyErr := strconv.Atoi(ready)
	totalCount, totalErr := strconv.Atoi(total)
	if readyErr != nil || totalErr != nil || readyCount < 0 ||
		readyCount > totalCount {
		return ""
	}
	return strconv.Itoa(readyCount) + "/" + strconv.Itoa(totalCount)
}
