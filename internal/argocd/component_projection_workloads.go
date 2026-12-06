package argocd

import (
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/robfig/cron/v3"
)

type componentContainersWire struct {
	Containers     componentItems[deploymentContainerWire] `json:"containers"`
	InitContainers componentItems[deploymentContainerWire] `json:"initContainers"`
}

type componentPodTemplate struct {
	Spec componentContainersWire `json:"spec"`
}

func componentContainers(
	result *ComponentDetails, wire componentContainersWire,
) {
	var summary DeploymentDetails
	addDeploymentContainers(&summary, wire.Containers.values, false)
	addDeploymentContainers(&summary, wire.InitContainers.values, true)
	result.Containers = summary.Containers
	result.Truncated = result.Truncated || wire.Containers.truncated ||
		wire.InitContainers.truncated ||
		len(wire.Containers.values)+len(wire.InitContainers.values) >
			maxComponentItems
	for _, containers := range [][]deploymentContainerWire{
		wire.Containers.values, wire.InitContainers.values,
	} {
		for _, container := range containers {
			result.Truncated = result.Truncated || len(container.Ports) > 32
		}
	}
}

type componentConditionWire struct {
	Type      string    `json:"type"`
	Status    string    `json:"status"`
	Reason    string    `json:"reason"`
	ChangedAt time.Time `json:"lastTransitionTime"`
}

func componentConditions(
	result *ComponentDetails, items componentItems[componentConditionWire],
	allowed ...string,
) {
	result.Truncated = result.Truncated || items.truncated
	for _, item := range items.values {
		if !slices.Contains(allowed, item.Type) {
			continue
		}
		switch item.Status {
		case "True", "False", "Unknown":
			if len(result.Conditions) == 16 {
				result.Truncated = true
				return
			}
			result.Conditions = append(result.Conditions, DeploymentCondition{
				Type: item.Type, Status: item.Status, ChangedAt: item.ChangedAt,
				Reason: workloadStatus(item.Reason),
			})
		}
	}
}

type componentControllerWire struct {
	Spec struct {
		Replicas       *int                 `json:"replicas"`
		Template       componentPodTemplate `json:"template"`
		UpdateStrategy struct {
			Type string `json:"type"`
		} `json:"updateStrategy"`
	} `json:"spec"`
	Status struct {
		Replicas               int                                    `json:"replicas"`
		ReadyReplicas          int                                    `json:"readyReplicas"`
		AvailableReplicas      int                                    `json:"availableReplicas"`
		UpdatedReplicas        int                                    `json:"updatedReplicas"`
		DesiredNumberScheduled int                                    `json:"desiredNumberScheduled"`
		CurrentNumberScheduled int                                    `json:"currentNumberScheduled"`
		NumberReady            int                                    `json:"numberReady"`
		NumberAvailable        int                                    `json:"numberAvailable"`
		UpdatedNumberScheduled int                                    `json:"updatedNumberScheduled"`
		Conditions             componentItems[componentConditionWire] `json:"conditions"`
	} `json:"status"`
}

func projectController(result *ComponentDetails, wire componentControllerWire) {
	status := wire.Status
	if result.Resource.Kind == "DaemonSet" {
		componentCount(result, "Desired", status.DesiredNumberScheduled)
		componentCount(result, "Current", status.CurrentNumberScheduled)
		componentCount(result, "Ready", status.NumberReady)
		componentCount(result, "Updated", status.UpdatedNumberScheduled)
		componentCount(result, "Available", status.NumberAvailable)
	} else {
		desired := 1
		if wire.Spec.Replicas != nil {
			desired = *wire.Spec.Replicas
		}
		componentCount(result, "Desired", desired)
		componentCount(result, "Current", status.Replicas)
		componentCount(result, "Ready", status.ReadyReplicas)
		if result.Resource.Kind == "StatefulSet" {
			componentCount(result, "Updated", status.UpdatedReplicas)
		}
		componentCount(result, "Available", status.AvailableReplicas)
	}
	if result.Resource.Kind != "ReplicaSet" {
		switch wire.Spec.UpdateStrategy.Type {
		case "", "RollingUpdate":
			componentField(result, "Strategy", "RollingUpdate")
		case "OnDelete":
			componentField(result, "Strategy", "OnDelete")
		}
	}
	componentContainers(result, wire.Spec.Template.Spec)
	componentConditions(result, status.Conditions, "ReplicaFailure")
}

type componentContainerStatusWire struct {
	Name     string `json:"name"`
	Ready    bool   `json:"ready"`
	Restarts int32  `json:"restartCount"`
}

type componentPodWire struct {
	Spec   componentContainersWire `json:"spec"`
	Status struct {
		Phase      string                                       `json:"phase"`
		Containers componentItems[componentContainerStatusWire] `json:"containerStatuses"`
		Init       componentItems[componentContainerStatusWire] `json:"initContainerStatuses"`
		Conditions componentItems[componentConditionWire]       `json:"conditions"`
	} `json:"status"`
}

func projectPod(result *ComponentDetails, wire componentPodWire) {
	status := wire.Status
	switch status.Phase {
	case "Pending", "Running", "Succeeded", "Failed", "Unknown":
		componentField(result, "Phase", status.Phase)
	}
	componentContainers(result, wire.Spec)
	componentConditions(result, status.Conditions,
		"PodScheduled", "Ready", "ContainersReady", "Initialized",
		"DisruptionTarget", "PodReadyToStartContainers",
		"PodResizePending", "PodResizeInProgress",
	)
	result.Truncated = result.Truncated || status.Containers.truncated ||
		status.Init.truncated
	if !wire.Spec.Containers.truncated && !wire.Spec.InitContainers.truncated &&
		!status.Containers.truncated && !status.Init.truncated &&
		len(wire.Spec.Containers.values) > 0 {
		componentField(result, "Ready containers", podReadiness(wire))
	}
	if !status.Containers.truncated && !status.Init.truncated &&
		len(status.Containers.values)+len(status.Init.values) > 0 {
		var restarts int64
		for _, states := range [][]componentContainerStatusWire{
			status.Containers.values, status.Init.values,
		} {
			for _, state := range states {
				restarts += int64(max(0, state.Restarts))
			}
		}
		componentField(result, "Restarts", strconv.FormatInt(restarts, 10))
	}
}

func podReadiness(wire componentPodWire) string {
	ready := make(map[string]bool)
	for _, state := range wire.Status.Containers.values {
		ready[state.Name] = state.Ready
	}
	for _, state := range wire.Status.Init.values {
		ready[state.Name] = state.Ready
	}
	count, total := 0, len(wire.Spec.Containers.values)
	for _, container := range wire.Spec.Containers.values {
		if ready[container.Name] {
			count++
		}
	}
	for _, container := range wire.Spec.InitContainers.values {
		if container.RestartPolicy == "Always" {
			total++
			if ready[container.Name] {
				count++
			}
		}
	}
	return strconv.Itoa(count) + "/" + strconv.Itoa(total)
}

type componentJobWire struct {
	Spec struct {
		Template componentPodTemplate `json:"template"`
	} `json:"spec"`
	Status struct {
		Active     int                                    `json:"active"`
		Succeeded  int                                    `json:"succeeded"`
		Failed     int                                    `json:"failed"`
		Ready      *int                                   `json:"ready"`
		Started    time.Time                              `json:"startTime"`
		Completed  time.Time                              `json:"completionTime"`
		Conditions componentItems[componentConditionWire] `json:"conditions"`
	} `json:"status"`
}

func projectJob(result *ComponentDetails, wire componentJobWire) {
	status := wire.Status
	componentCount(result, "Active", status.Active)
	componentCount(result, "Succeeded", status.Succeeded)
	componentCount(result, "Failed", status.Failed)
	if status.Ready != nil {
		componentCount(result, "Ready", *status.Ready)
	}
	componentTime(result, "Started", status.Started)
	componentTime(result, "Completed", status.Completed)
	componentConditions(result, status.Conditions, "Complete", "Failed",
		"Suspended", "FailureTarget", "SuccessCriteriaMet",
	)
	componentContainers(result, wire.Spec.Template.Spec)
}

type componentCronJobWire struct {
	Spec struct {
		Schedule    string `json:"schedule"`
		TimeZone    string `json:"timeZone"`
		Suspend     bool   `json:"suspend"`
		JobTemplate struct {
			Spec struct {
				Template componentPodTemplate `json:"template"`
			} `json:"spec"`
		} `json:"jobTemplate"`
	} `json:"spec"`
	Status struct {
		Active        componentItems[struct{}] `json:"active"`
		LastScheduled time.Time                `json:"lastScheduleTime"`
		LastSucceeded time.Time                `json:"lastSuccessfulTime"`
	} `json:"status"`
}

var componentTimeZone = regexp.MustCompile(`^[A-Za-z0-9_+/-]{1,64}$`)

func projectCronJob(result *ComponentDetails, wire componentCronJobWire) {
	spec, status := wire.Spec, wire.Status
	if len(spec.Schedule) <= 128 && !strings.Contains(spec.Schedule, "=") {
		schedule := strings.Join(strings.Fields(spec.Schedule), " ")
		if _, err := cron.ParseStandard(schedule); err == nil {
			componentField(result, "Schedule", schedule)
		}
	}
	if componentTimeZone.MatchString(spec.TimeZone) {
		componentField(result, "Time zone", spec.TimeZone)
	}
	componentField(result, "Suspended", strconv.FormatBool(spec.Suspend))
	if status.Active.truncated {
		componentField(
			result,
			"Active jobs",
			strconv.Itoa(maxComponentItems)+"+",
		)
		result.Truncated = true
	} else {
		componentCount(result, "Active jobs", len(status.Active.values))
	}
	componentTime(result, "Last scheduled", status.LastScheduled)
	componentTime(result, "Last succeeded", status.LastSucceeded)
	componentContainers(result, spec.JobTemplate.Spec.Template.Spec)
}

func componentTime(result *ComponentDetails, name string, value time.Time) {
	if !value.IsZero() {
		componentField(result, name, value.UTC().Format(time.RFC3339))
	}
}
