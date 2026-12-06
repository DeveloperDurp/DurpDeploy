package argocd

import (
	"context"
	"encoding/json"
	"errors"
	"regexp"
	"strings"
	"time"
)

var ErrDeploymentMissing = errors.New(
	"deployment unavailable in the linked Application",
)

// swagger:model ArgoDeploymentDetails
type DeploymentDetails struct {
	Resource          Resource              `json:"resource"`
	CreatedAt         time.Time             `json:"created_at"`
	DesiredReplicas   int                   `json:"desired_replicas"`
	Replicas          int                   `json:"replicas"`
	ReadyReplicas     int                   `json:"ready_replicas"`
	UpdatedReplicas   int                   `json:"updated_replicas"`
	AvailableReplicas int                   `json:"available_replicas"`
	Strategy          string                `json:"strategy"`
	Containers        []DeploymentContainer `json:"containers"`
	Conditions        []DeploymentCondition `json:"conditions"`
	Pods              []DeploymentPod       `json:"pods"`
	PodsUnavailable   bool                  `json:"pods_unavailable"`
	PodsTruncated     bool                  `json:"pods_truncated"`
}

type DeploymentContainer struct {
	Name  string `json:"name"`
	Image string `json:"image"`
	Ports []int  `json:"ports"`
	Init  bool   `json:"init"`
}

type DeploymentCondition struct {
	Type      string    `json:"type"`
	Status    string    `json:"status"`
	Reason    string    `json:"reason"`
	ChangedAt time.Time `json:"changed_at"`
}

type DeploymentPod struct {
	Name       string    `json:"name"`
	ReplicaSet string    `json:"replica_set"`
	Status     string    `json:"status"`
	Health     string    `json:"health"`
	Ready      string    `json:"ready"`
	Restarts   *int      `json:"restarts"`
	CreatedAt  time.Time `json:"created_at"`
}

type deploymentContainerWire struct {
	Name          string `json:"name"`
	Image         string `json:"image"`
	RestartPolicy string `json:"restartPolicy"`
	Ports         workloadItems[struct {
		Port int `json:"containerPort"`
	}] `json:"ports"`
}

type deploymentWire struct {
	APIVersion string `json:"apiVersion"`
	Kind       string `json:"kind"`
	Metadata   struct {
		Name      string    `json:"name"`
		Namespace string    `json:"namespace"`
		UID       string    `json:"uid"`
		CreatedAt time.Time `json:"creationTimestamp"`
	} `json:"metadata"`
	Spec struct {
		Replicas *int `json:"replicas"`
		Strategy struct {
			Type string `json:"type"`
		} `json:"strategy"`
		Template struct {
			Spec struct {
				Containers     workloadItems[deploymentContainerWire] `json:"containers"`
				InitContainers workloadItems[deploymentContainerWire] `json:"initContainers"`
			} `json:"spec"`
		} `json:"template"`
	} `json:"spec"`
	Status struct {
		Replicas          int `json:"replicas"`
		ReadyReplicas     int `json:"readyReplicas"`
		UpdatedReplicas   int `json:"updatedReplicas"`
		AvailableReplicas int `json:"availableReplicas"`
		Conditions        workloadItems[struct {
			Type      string    `json:"type"`
			Status    string    `json:"status"`
			Reason    string    `json:"reason"`
			ChangedAt time.Time `json:"lastTransitionTime"`
		}] `json:"conditions"`
	} `json:"status"`
}

func (a Application) DeploymentResource(name string) (Resource, bool) {
	return a.ComponentResource(
		ComponentKey{Group: "apps", Kind: "Deployment", Name: name},
	)
}

// ReadDeployment projects only operational fields from one tracked workload.
func (c *Client) ReadDeployment(
	ctx context.Context, application Application, name string,
) (DeploymentDetails, error) {
	var result DeploymentDetails
	resource, ok := application.DeploymentResource(name)
	if !ok {
		return result, ErrDeploymentMissing
	}
	manifest, err := c.readComponentManifest(ctx, resource, "v1")
	if errors.Is(err, ErrComponentMissing) {
		return result, ErrDeploymentMissing
	}
	if err != nil {
		return result, err
	}
	var live deploymentWire
	if json.Unmarshal(manifest, &live) != nil ||
		live.APIVersion != "apps/v1" || live.Kind != "Deployment" ||
		live.Metadata.Name != resource.Name ||
		live.Metadata.Namespace != resource.Namespace ||
		!validUID(live.Metadata.UID) {
		return result, ErrUnavailable
	}
	result = projectDeployment(resource, live)
	if err := c.readDeploymentPods(ctx, &result, live.Metadata.UID); err != nil {
		return DeploymentDetails{}, err
	}
	return result, nil
}

func projectDeployment(
	resource Resource,
	live deploymentWire,
) DeploymentDetails {
	replicas := 1
	if live.Spec.Replicas != nil {
		replicas = max(0, *live.Spec.Replicas)
	}
	result := DeploymentDetails{
		Resource: resource, CreatedAt: live.Metadata.CreatedAt,
		DesiredReplicas: replicas, Replicas: max(0, live.Status.Replicas),
		ReadyReplicas:     max(0, live.Status.ReadyReplicas),
		UpdatedReplicas:   max(0, live.Status.UpdatedReplicas),
		AvailableReplicas: max(0, live.Status.AvailableReplicas),
		Strategy:          workloadStatus(live.Spec.Strategy.Type),
		Containers:        []DeploymentContainer{},
		Conditions:        []DeploymentCondition{},
		Pods:              []DeploymentPod{},
	}
	template := live.Spec.Template.Spec
	addDeploymentContainers(&result, template.Containers, false)
	addDeploymentContainers(&result, template.InitContainers, true)
	for _, condition := range live.Status.Conditions {
		switch condition.Type {
		case "Available", "Progressing", "ReplicaFailure":
			result.Conditions = append(result.Conditions, DeploymentCondition{
				Type: condition.Type, Status: workloadStatus(condition.Status),
				Reason: workloadStatus(
					condition.Reason,
				), ChangedAt: condition.ChangedAt,
			})
		}
		if len(result.Conditions) == 16 {
			break
		}
	}
	return result
}

var (
	workloadStatusPattern = regexp.MustCompile(
		`^[A-Za-z0-9][A-Za-z0-9:/_-]{0,63}$`,
	)
	workloadImagePattern = regexp.MustCompile(
		`^[A-Za-z0-9\[][A-Za-z0-9._:/@\[\]-]{0,511}$`,
	)
	workloadDigestPattern = regexp.MustCompile(
		`^[a-z0-9_+.-]+:[a-fA-F0-9]{32,}$`,
	)
)

func workloadStatus(value string) string {
	if workloadStatusPattern.MatchString(value) {
		return value
	}
	return ""
}

func workloadImage(value string) string {
	_, digest, pinned := strings.Cut(value, "@")
	if !workloadImagePattern.MatchString(value) ||
		(pinned && !workloadDigestPattern.MatchString(digest)) {
		return ""
	}
	return value
}

func addDeploymentContainers(
	result *DeploymentDetails, containers []deploymentContainerWire, init bool,
) {
	for _, container := range containers {
		if len(result.Containers) == 64 {
			return
		}
		if !validName(container.Name, 63) {
			continue
		}
		summary := DeploymentContainer{
			Name: container.Name, Image: workloadImage(container.Image), Init: init,
			Ports: []int{},
		}
		for _, port := range container.Ports {
			if port.Port > 0 && port.Port <= 65535 {
				summary.Ports = append(summary.Ports, port.Port)
			}
			if len(summary.Ports) == 32 {
				break
			}
		}
		result.Containers = append(result.Containers, summary)
	}
}
