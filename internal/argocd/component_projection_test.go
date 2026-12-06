package argocd

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
)

func TestProjectComponentSpec(t *testing.T) {
	for _, test := range []struct {
		kind       string
		version    string
		manifest   string
		fields     []Info
		ports      []ComponentPort
		containers int
		conditions int
	}{
		{
			kind: "Service", version: "v1",
			manifest: `{"spec":{"type":"NodePort","clusterIP":"fd00::10",
				"selector":{"redacted":"PRIVATE_VALUE"},
				"ports":[{"name":"http","port":80,"targetPort":"web","nodePort":30080},
					{"name":"metrics","port":9100,"targetPort":9090},
					{"port":8080,"protocol":"UDP"},
					{"port":9999,"targetPort":"PRIVATE_VALUE"}]}}`,
			fields: []Info{{"Type", "NodePort"}, {"Cluster IP", "fd00::10"}},
			ports: []ComponentPort{
				{Name: "http", Port: 80, TargetPort: "web", NodePort: 30080, Protocol: "TCP"},
				{Name: "metrics", Port: 9100, TargetPort: "9090", Protocol: "TCP"},
				{Port: 8080, TargetPort: "8080", Protocol: "UDP"},
				{Port: 9999, Protocol: "TCP"},
			},
		},
		{
			kind: "Service", version: "v1",
			manifest: `{"spec":{"type":"ExternalName","externalName":"db.example.test."}}`,
			fields: []Info{
				{"Type", "ExternalName"}, {"External name", "db.example.test."},
			},
		},
		{
			kind: "StatefulSet", version: "apps/v1",
			manifest: `{"spec":{"replicas":2,"updateStrategy":{"type":"OnDelete"},
				"template":{"spec":{"containers":[{"name":"db","image":"db:1"}]}}},
				"status":{"replicas":2,"currentReplicas":1,"readyReplicas":1,
				"updatedReplicas":1,"availableReplicas":1}}`,
			fields: []Info{
				{"Desired", "2"}, {"Current", "2"}, {"Ready", "1"}, {"Updated", "1"},
				{"Available", "1"}, {"Strategy", "OnDelete"},
			},
			containers: 1,
		},
		{
			kind: "DaemonSet", version: "apps/v1",
			manifest: `{"status":{"desiredNumberScheduled":4,"currentNumberScheduled":3,
				"numberReady":2,"updatedNumberScheduled":2,"numberAvailable":1}}`,
			fields: []Info{
				{"Desired", "4"}, {"Current", "3"}, {"Ready", "2"}, {"Updated", "2"},
				{"Available", "1"}, {"Strategy", "RollingUpdate"},
			},
		},
		{
			kind: "ReplicaSet", version: "apps/v1",
			manifest: `{"status":{"replicas":1,"readyReplicas":1,"availableReplicas":1,
				"conditions":[{"type":"ReplicaFailure","status":"False",
					"message":"PRIVATE_VALUE"}]}}`,
			fields: []Info{
				{"Desired", "1"}, {"Current", "1"}, {"Ready", "1"}, {"Available", "1"},
			},
			conditions: 1,
		},
		{
			kind: "Pod", version: "v1",
			manifest: `{"spec":{"containers":[
				{"name":"web","image":"web:1","ports":[{"containerPort":8080}],
					"env":[{"name":"TEST","value":"PRIVATE_VALUE"}]},
				{"name":"sidecar","image":"sidecar:1"}],
				"initContainers":[{"name":"prepare","image":"prepare:1"},
					{"name":"proxy","image":"proxy:1","restartPolicy":"Always"}]},
				"status":{"phase":"Running","conditions":[{"type":"Ready","status":"False",
					"reason":"ContainersNotReady","message":"PRIVATE_VALUE"}],
					"containerStatuses":[{"name":"web","ready":true,"restartCount":2}],
					"initContainerStatuses":[{"name":"prepare","ready":true,"restartCount":1},
						{"name":"proxy","ready":false}]}}`,
			fields: []Info{
				{"Phase", "Running"}, {"Ready containers", "1/3"}, {"Restarts", "3"},
			},
			containers: 4,
			conditions: 1,
		},
		{
			kind: "Job", version: "batch/v1",
			manifest: `{"status":{"succeeded":1,"ready":0,
				"completionTime":"2026-11-29T12:00:00Z",
				"conditions":[{"type":"Complete","status":"True","message":"PRIVATE_VALUE"}]}}`,
			fields: []Info{
				{"Active", "0"}, {"Succeeded", "1"}, {"Failed", "0"}, {"Ready", "0"},
				{"Completed", "2026-11-29T12:00:00Z"},
			},
			conditions: 1,
		},
		{
			kind: "CronJob", version: "batch/v1",
			manifest: `{"spec":{"schedule":"0 15 * * MON-FRI","timeZone":"Etc/UTC",
				"suspend":true,"jobTemplate":{"spec":{"template":{"spec":{
					"containers":[{"name":"batch","image":"batch:1","args":["PRIVATE_VALUE"]}]
				}}}}},
				"status":{"active":[{"name":"batch-1"}],
					"lastScheduleTime":"2026-11-29T12:00:00Z"}}`,
			fields: []Info{
				{"Schedule", "0 15 * * MON-FRI"}, {"Time zone", "Etc/UTC"},
				{"Suspended", "true"}, {"Active jobs", "1"},
				{"Last scheduled", "2026-11-29T12:00:00Z"},
			},
			containers: 1,
		},
		{
			kind: "Ingress", version: "networking.k8s.io/v1",
			manifest: `{"spec":{"ingressClassName":"public","tls":[{"secretName":"PRIVATE_VALUE"}],
				"defaultBackend":{"service":{"name":"default","port":{"name":"http"}}},
				"rules":[{"host":"*.example.test","http":{"paths":[{"path":"/PRIVATE_VALUE",
					"backend":{"service":{"name":"web","port":{"number":8080}}}}]}}]}}`,
			fields: []Info{
				{"Class", "public"}, {"Default backend", "default:http"},
				{"Host", "*.example.test"}, {"Backend", "web:8080"},
			},
		},
		{
			kind: "PersistentVolumeClaim", version: "v1",
			manifest: `{"spec":{"storageClassName":"standard","volumeName":"pv-1",
				"resources":{"requests":{"storage":"2Gi","PRIVATE_VALUE":"1"}}},
				"status":{"phase":"Bound","capacity":{"storage":"3Gi"}}}`,
			fields: []Info{
				{"Phase", "Bound"}, {"Storage class", "standard"},
				{"Requested storage", "2Gi"}, {"Capacity", "3Gi"},
			},
		},
		{
			kind: "Service", version: "operator.example.test/v1beta1",
			manifest: `{"spec":{"type":"LoadBalancer","clusterIP":"fd00::10"},
				"status":{"conditions":[{"type":"Ready","status":"True",
					"reason":"PRIVATE_VALUE"}]}}`,
		},
	} {
		t.Run(test.version+"/"+test.kind, func(t *testing.T) {
			details := ComponentDetails{
				Resource: Resource{Kind: test.kind}, APIVersion: test.version,
			}
			if err := projectComponentSpec(&details, []byte(test.manifest)); err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(details.Fields, test.fields) {
				t.Errorf("fields = %v, want %v", details.Fields, test.fields)
			}
			if !slices.Equal(details.Ports, test.ports) {
				t.Errorf("ports = %v, want %v", details.Ports, test.ports)
			}
			if len(details.Containers) != test.containers ||
				len(details.Conditions) != test.conditions {
				t.Errorf(
					"containers = %v, conditions = %v",
					details.Containers,
					details.Conditions,
				)
			}
			assertProjectedComponentPrivateData(t, details)
		})
	}
}

func TestComponentKeysAreRedactedAndBounded(t *testing.T) {
	for _, tc := range []struct {
		kind     string
		manifest string
		keys     []string
	}{
		{
			kind: "Secret",
			manifest: `{"data":{"token":"PRIVATE_VALUE","password":"PRIVATE_VALUE"},
				"stringData":{"PRIVATE_VALUE":"PRIVATE_VALUE"}}`,
			keys: []string{"password", "token"},
		},
		{
			kind: "ConfigMap",
			manifest: `{"data":{"display.conf":"PRIVATE_VALUE"},
				"binaryData":{"asset.bin":"PRIVATE_VALUE"}}`,
			keys: []string{"asset.bin", "display.conf"},
		},
	} {
		t.Run(tc.kind, func(t *testing.T) {
			details := ComponentDetails{
				Resource:   Resource{Kind: tc.kind},
				APIVersion: "v1",
			}
			if err := projectComponentSpec(&details, []byte(tc.manifest)); err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(details.Keys, tc.keys) {
				t.Errorf("keys = %v, want %v", details.Keys, tc.keys)
			}
			assertProjectedComponentPrivateData(t, details)
		})
	}

	data := make(map[string]string)
	for i := range maxComponentItems + 1 {
		data[fmt.Sprintf("key-%02d", i)] = "PRIVATE_VALUE"
	}
	manifest, err := json.Marshal(map[string]any{"data": data})
	if err != nil {
		t.Fatal(err)
	}
	details := ComponentDetails{
		Resource:   Resource{Kind: "Secret"},
		APIVersion: "v1",
	}
	if err := projectComponentSpec(&details, manifest); err != nil {
		t.Fatal(err)
	}
	if !details.Truncated || len(details.Keys) != maxComponentItems {
		t.Errorf(
			"keys = %d, truncated = %v",
			len(details.Keys),
			details.Truncated,
		)
	}
	assertProjectedComponentPrivateData(t, details)
}

func assertProjectedComponentPrivateData(
	t *testing.T,
	details ComponentDetails,
) {
	t.Helper()
	encoded, err := json.Marshal(details)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(encoded), "PRIVATE_VALUE") {
		t.Error("projection contains private data")
	}
}
