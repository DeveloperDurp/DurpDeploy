package argocd

import (
	"bytes"
	"encoding/json"
	"net/netip"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

const maxComponentItems = 64

// projectComponentSpec decodes only the selected fields of each built-in kind.
// Other resources keep the identity and status from the Application inventory.
func projectComponentSpec(result *ComponentDetails, manifest []byte) error {
	switch result.APIVersion + "/" + result.Resource.Kind {
	case "v1/Service":
		return decodeComponent(result, manifest, projectService)
	case "v1/ConfigMap", "v1/Secret":
		return decodeComponent(result, manifest, projectComponentKeys)
	case "apps/v1/StatefulSet", "apps/v1/DaemonSet", "apps/v1/ReplicaSet":
		return decodeComponent(result, manifest, projectController)
	case "v1/Pod":
		return decodeComponent(result, manifest, projectPod)
	case "batch/v1/Job":
		return decodeComponent(result, manifest, projectJob)
	case "batch/v1/CronJob":
		return decodeComponent(result, manifest, projectCronJob)
	case "networking.k8s.io/v1/Ingress":
		return decodeComponent(result, manifest, projectIngress)
	case "v1/PersistentVolumeClaim":
		return decodeComponent(result, manifest, projectClaim)
	}
	return nil
}

func decodeComponent[T any](
	result *ComponentDetails,
	manifest []byte,
	project func(*ComponentDetails, T),
) error {
	var wire T
	if json.Unmarshal(manifest, &wire) != nil {
		return ErrUnavailable
	}
	project(result, wire)
	return nil
}

type componentItems[T any] struct {
	values    []T
	truncated bool
}

func (items *componentItems[T]) UnmarshalJSON(data []byte) error {
	values, truncated, err := decodeWorkloadItems[T](data, maxComponentItems)
	items.values, items.truncated = values, truncated
	return err
}

func componentField(result *ComponentDetails, name, value string) {
	if value == "" {
		return
	}
	if len(result.Fields) >= maxComponentItems {
		result.Truncated = true
		return
	}
	result.Fields = append(result.Fields, Info{Name: name, Value: value})
}

func componentCount(result *ComponentDetails, name string, value int) {
	componentField(result, name, strconv.Itoa(max(0, value)))
}

type componentServiceWire struct {
	Spec struct {
		Type         string `json:"type"`
		ClusterIP    string `json:"clusterIP"`
		ExternalName string `json:"externalName"`
		Ports        componentItems[struct {
			Name       string          `json:"name"`
			Protocol   string          `json:"protocol"`
			TargetPort json.RawMessage `json:"targetPort"`
			Port       int             `json:"port"`
			NodePort   int             `json:"nodePort"`
		}] `json:"ports"`
	} `json:"spec"`
}

func projectService(result *ComponentDetails, wire componentServiceWire) {
	spec := wire.Spec
	switch spec.Type {
	case "", "ClusterIP":
		componentField(result, "Type", "ClusterIP")
	case "NodePort", "LoadBalancer", "ExternalName":
		componentField(result, "Type", spec.Type)
	}
	if spec.ClusterIP == "None" {
		componentField(result, "Cluster IP", spec.ClusterIP)
	} else if ip, err := netip.ParseAddr(spec.ClusterIP); err == nil &&
		ip.Zone() == "" {
		componentField(result, "Cluster IP", ip.String())
	}
	if validName(strings.TrimSuffix(spec.ExternalName, "."), 253) {
		componentField(result, "External name", spec.ExternalName)
	}
	result.Truncated = result.Truncated || spec.Ports.truncated
	for _, port := range spec.Ports.values {
		if !componentPortNumber(port.Port) {
			continue
		}
		summary := ComponentPort{Port: port.Port}
		if validNamespace(port.Name) {
			summary.Name = port.Name
		}
		switch port.Protocol {
		case "", "TCP":
			summary.Protocol = "TCP"
		case "UDP", "SCTP":
			summary.Protocol = port.Protocol
		}
		if componentPortNumber(port.NodePort) {
			summary.NodePort = port.NodePort
		}
		summary.TargetPort = serviceTargetPort(port.TargetPort, port.Port)
		result.Ports = append(result.Ports, summary)
	}
}

func componentPortNumber(port int) bool {
	return port > 0 && port <= 65535
}

func serviceTargetPort(raw json.RawMessage, fallback int) string {
	if len(raw) == 0 || bytes.Equal(raw, []byte("null")) {
		return strconv.Itoa(fallback)
	}
	var name string
	if raw[0] == '"' {
		if json.Unmarshal(raw, &name) == nil && validNamespace(name) {
			return name
		}
		return ""
	}
	number, err := strconv.Atoi(string(raw))
	if err == nil && componentPortNumber(number) {
		return strconv.Itoa(number)
	}
	return ""
}

type componentKeysWire struct {
	Data       componentKeySet `json:"data"`
	BinaryData componentKeySet `json:"binaryData"`
}

type componentKeySet struct {
	keys      []string
	truncated bool
}

var componentKeyPattern = regexp.MustCompile(`^[A-Za-z0-9._-]{1,253}$`)

type discardedComponentValue struct{}

func (*discardedComponentValue) UnmarshalJSON([]byte) error { return nil }

func (keys *componentKeySet) UnmarshalJSON(data []byte) error {
	*keys = componentKeySet{}
	if bytes.Equal(data, []byte("null")) {
		return nil
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	token, err := decoder.Token()
	if err != nil || token != json.Delim('{') {
		return ErrUnavailable
	}
	for decoder.More() {
		token, err := decoder.Token()
		key, ok := token.(string)
		if err != nil || !ok {
			return ErrUnavailable
		}
		if componentKeyPattern.MatchString(key) {
			if len(keys.keys) == maxComponentItems {
				keys.truncated = true
				return nil
			}
			keys.keys = append(keys.keys, key)
		}
		var value discardedComponentValue
		if decoder.Decode(&value) != nil {
			return ErrUnavailable
		}
	}
	return nil
}

func projectComponentKeys(result *ComponentDetails, wire componentKeysWire) {
	result.Keys = append(result.Keys, wire.Data.keys...)
	result.Truncated = result.Truncated || wire.Data.truncated
	if result.Resource.Kind == "ConfigMap" {
		result.Keys = append(result.Keys, wire.BinaryData.keys...)
		result.Truncated = result.Truncated || wire.BinaryData.truncated
	}
	slices.Sort(result.Keys)
	result.Keys = slices.Compact(result.Keys)
	if len(result.Keys) > maxComponentItems {
		result.Keys = result.Keys[:maxComponentItems]
		result.Truncated = true
	}
}

type componentIngressBackend struct {
	Service struct {
		Name string `json:"name"`
		Port struct {
			Name   string `json:"name"`
			Number int    `json:"number"`
		} `json:"port"`
	} `json:"service"`
	Resource struct {
		Kind string `json:"kind"`
		Name string `json:"name"`
	} `json:"resource"`
}

type componentIngressWire struct {
	Spec struct {
		Class   string                  `json:"ingressClassName"`
		Default componentIngressBackend `json:"defaultBackend"`
		Rules   componentItems[struct {
			Host string `json:"host"`
			HTTP struct {
				Paths componentItems[struct {
					Backend componentIngressBackend `json:"backend"`
				}] `json:"paths"`
			} `json:"http"`
		}] `json:"rules"`
	} `json:"spec"`
}

func projectIngress(result *ComponentDetails, wire componentIngressWire) {
	if validName(wire.Spec.Class, 253) {
		componentField(result, "Class", wire.Spec.Class)
	}
	componentField(result, "Default backend", ingressBackend(wire.Spec.Default))
	result.Truncated = result.Truncated || wire.Spec.Rules.truncated
	for _, rule := range wire.Spec.Rules.values {
		if validName(strings.TrimPrefix(rule.Host, "*."), 253) &&
			len(rule.Host) <= 253 {
			componentField(result, "Host", rule.Host)
		}
		result.Truncated = result.Truncated || rule.HTTP.Paths.truncated
		for _, path := range rule.HTTP.Paths.values {
			componentField(result, "Backend", ingressBackend(path.Backend))
		}
	}
}

func ingressBackend(backend componentIngressBackend) string {
	if validName(backend.Service.Name, 253) {
		port := backend.Service.Port
		switch {
		case validNamespace(port.Name):
			return backend.Service.Name + ":" + port.Name
		case componentPortNumber(port.Number):
			return backend.Service.Name + ":" + strconv.Itoa(port.Number)
		}
	}
	if kind := workloadStatus(backend.Resource.Kind); kind != "" &&
		validName(backend.Resource.Name, 253) {
		return kind + "/" + backend.Resource.Name
	}
	return ""
}

type componentStorage struct {
	Storage string `json:"storage"`
}

type componentClaimWire struct {
	Spec struct {
		StorageClass string `json:"storageClassName"`
		Resources    struct {
			Requests componentStorage `json:"requests"`
		} `json:"resources"`
	} `json:"spec"`
	Status struct {
		Phase    string           `json:"phase"`
		Capacity componentStorage `json:"capacity"`
	} `json:"status"`
}

var componentQuantity = regexp.MustCompile(
	`^[+]?(?:[0-9]+(?:\.[0-9]*)?|\.[0-9]+)(?:[eE][+-]?[0-9]+|[KMGTPE]i|[numkMGTPE])?$`,
)

func projectClaim(result *ComponentDetails, wire componentClaimWire) {
	switch wire.Status.Phase {
	case "Pending", "Bound", "Lost":
		componentField(result, "Phase", wire.Status.Phase)
	}
	if validName(wire.Spec.StorageClass, 253) {
		componentField(result, "Storage class", wire.Spec.StorageClass)
	}
	request := wire.Spec.Resources.Requests.Storage
	if len(request) <= 64 && componentQuantity.MatchString(request) {
		componentField(result, "Requested storage", request)
	}
	capacity := wire.Status.Capacity.Storage
	if len(capacity) <= 64 && componentQuantity.MatchString(capacity) {
		componentField(result, "Capacity", capacity)
	}
}
