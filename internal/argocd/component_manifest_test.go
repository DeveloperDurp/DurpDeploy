package argocd

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"
)

const componentManifestLive = `{
  "apiVersion":"apps/v1","kind":"Deployment",
  "metadata":{"name":"web","namespace":"application",
    "annotations":{"kubectl.kubernetes.io/last-applied-configuration":"sensitive-annotation"},
    "managedFields":[{"manager":"sensitive-manager"}]},
  "spec":{"replicas":4,"largeInteger":9007199254740993,
	"selector":{"matchLabels":{"app":"web","example.com/private-label":"sensitive-label"},
		"matchExpressions":[{"key":"example.com/private-label","operator":"In","values":["sensitive-expression"]},
		  {"key":"app","operator":"In","values":["visible-selector"]}]},
    "template":{"metadata":{"annotations":{"custom":"sensitive-nested-annotation"}},
	  "spec":{"automountServiceAccountToken":false,
		"tolerations":[{"key":"example.com/private-label","value":"sensitive-toleration"}],
		"containers":[{"name":"app","image":"example/image:1",
        "env":[{"name":"LITERAL","value":"sensitive-env"},
          {"name":"REFERENCE","valueFrom":{"secretKeyRef":{"name":"my-secret","key":"foo"}}}],
        "databasePassword":"sensitive-password",
        "httpHeaders":[{"name":"Authorization","value":"sensitive-header"}]}]}}},
  "status":{"message":"sensitive-status"}
}`

const componentManifestDesired = `{
  "apiVersion":"apps/v1","kind":"Deployment","metadata":{"name":"web"},
  "spec":{"replicas":6,"template":{"spec":{"containers":[{"name":"app",
    "image":"example/image:2"}]}}}
}`

var componentManifestResource = Resource{
	Group: "apps", Kind: "Deployment", Namespace: "application", Name: "web",
}

func TestReadComponentManifestComparison(t *testing.T) {
	item := componentManifestItem(
		componentManifestResource,
		componentManifestLive,
		componentManifestDesired,
	)
	other := item
	other.Namespace = "foreign"
	client, _ := fixtureClient(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet ||
			r.URL.Path != "/api/v1/applications/example/managed-resources" ||
			r.Header.Get("Authorization") != "Bearer private-token" {
			t.Error(
				"managed resource request did not use the linked Application",
			)
		}
		query := r.URL.Query()
		for key, want := range map[string]string{
			"appNamespace": "argocd", "project": "development", "group": "apps",
			"kind": "Deployment", "namespace": "application", "name": "web",
		} {
			if values := query[key]; len(values) != 1 || values[0] != want {
				t.Errorf("wrong %s in managed-resource request", key)
			}
		}
		writeComponentManifestItems(t, w, other, item)
	})
	result, err := client.ReadComponentManifestComparison(
		t.Context(), componentManifestResource,
	)
	if err != nil {
		t.Fatal(err)
	}
	assertComponentManifestText(
		t,
		result.LiveYAML,
		"replicas: 4",
		"image: example/image:1",
		"largeInteger: 9007199254740993",
		"app: web",
		"example.com/private-label:",
		"automountServiceAccountToken: false",
		"name: LITERAL",
		"name: REFERENCE",
		"secretKeyRef:",
		`[redacted]`,
	)
	assertComponentManifestText(t, result.DesiredYAML,
		"replicas: 6", "image: example/image:2",
	)
	assertComponentManifestText(t, result.Diff,
		"--- live.yaml", "+++ desired.yaml",
		"-  replicas: 4", "+  replicas: 6",
	)
}

func TestComponentManifestComparisonScope(t *testing.T) {
	ok := componentManifestItem(
		componentManifestResource,
		componentManifestLive,
		componentManifestDesired,
	)
	foreign := ok
	foreign.Namespace = "foreign"
	for _, tc := range []struct {
		name  string
		items []componentManagedResource
		want  error
	}{
		{"missing", []componentManagedResource{foreign}, ErrComponentMissing},
		{"duplicate", []componentManagedResource{ok, ok}, ErrUnavailable},
		{"inner namespace", []componentManagedResource{componentManifestItem(
			componentManifestResource, componentManifestLive,
			strings.Replace(componentManifestDesired, `"name":"web"`,
				`"name":"web","namespace":"other"`, 1),
		)}, ErrUnavailable},
		{"inner group", []componentManagedResource{componentManifestItem(
			componentManifestResource,
			strings.Replace(componentManifestLive, `"apps/v1"`, `"other/v1"`, 1),
			componentManifestDesired,
		)}, ErrUnavailable},
		{"missing live namespace", []componentManagedResource{componentManifestItem(
			componentManifestResource, componentManifestDesired, componentManifestDesired,
		)}, ErrUnavailable},
	} {
		t.Run(tc.name, func(t *testing.T) {
			client, _ := fixtureClient(
				t,
				func(w http.ResponseWriter, _ *http.Request) {
					writeComponentManifestItems(t, w, tc.items...)
				},
			)
			result, err := client.ReadComponentManifestComparison(
				t.Context(), componentManifestResource,
			)
			if !errors.Is(err, tc.want) || result != (ComponentManifest{}) {
				t.Fatalf(
					"expected %v with empty response, got %v",
					tc.want,
					err,
				)
			}
		})
	}
}

func TestComponentManifestComparisonRedactsCoreData(t *testing.T) {
	for _, kind := range []string{"Secret", "ConfigMap"} {
		t.Run(kind, func(t *testing.T) {
			resource := Resource{
				Kind:      kind,
				Name:      "credentials",
				Namespace: "app",
			}
			live := `{"apiVersion":"v1","kind":"` + kind + `","metadata":{
          "name":"credentials","namespace":"app"},
          "data":{"app.conf":"sensitive-data"},
          "binaryData":{"file":"sensitive-binary"},
          "stringData":{"text":"sensitive-text"}}`
			desired := strings.Replace(
				live,
				"sensitive-data",
				"sensitive-other",
				1,
			)
			item := componentManifestItem(resource, live, desired)
			result, err := projectComponentComparison(
				t.Context(),
				resource,
				item,
			)
			if err != nil {
				t.Fatal(err)
			}
			for _, yaml := range []string{result.LiveYAML, result.DesiredYAML} {
				assertComponentManifestText(t, yaml,
					"app.conf:", "file:", "text:", `[redacted]`,
				)
			}
			if result.Diff != "" {
				t.Fatal(
					"a value change in redacted data leaked into the fallback diff",
				)
			}
			item.LiveState = strings.Replace(
				live,
				`"apiVersion":"v1"`,
				`"apiVersion":"v2"`,
				1,
			)
			result, err = projectComponentComparison(
				t.Context(),
				resource,
				item,
			)
			if !errors.Is(err, ErrUnavailable) ||
				result != (ComponentManifest{}) {
				t.Fatal("unsupported Kubernetes API version returned data")
			}
		})
	}
}

func TestComponentManifestComparisonAbsentStates(t *testing.T) {
	for _, tc := range []struct {
		name, live, desired, change, header string
	}{
		{"creation", "null", componentManifestDesired,
			"+  replicas: 6", "--- live.yaml"},
		{"deletion", componentManifestLive, "null",
			"-  replicas: 4", "+++ desired.yaml"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			item := componentManifestItem(
				componentManifestResource,
				tc.live,
				tc.desired,
			)
			result, err := projectComponentComparison(
				t.Context(),
				componentManifestResource,
				item,
			)
			if err != nil {
				t.Fatal(err)
			}
			if (result.LiveYAML == "") != (tc.live == "null") ||
				(result.DesiredYAML == "") != (tc.desired == "null") {
				t.Fatal("the absent state was rendered as a manifest")
			}
			assertComponentManifestText(t, result.Diff, tc.change, tc.header)
		})
	}
}

func TestComponentManifestHidesKubernetesDefaults(t *testing.T) {
	resource := componentManifestResource
	live := `{"apiVersion":"apps/v1","kind":"Deployment","metadata":{
		"name":"web","namespace":"application","resourceVersion":"42"},
		"spec":{"template":{"spec":{"dnsPolicy":"ClusterFirst","containers":[
			{"name":"web","image":"example/image:1","imagePullPolicy":"IfNotPresent"}]}}}}`
	desired := `{"apiVersion":"apps/v1","kind":"Deployment","metadata":{"name":"web"},
		"spec":{"template":{"spec":{"containers":[{"name":"web","image":"example/image:2"}]}}}}`
	item := componentManifestItem(resource, live, desired)
	item.PredictedLive = strings.Replace(
		live,
		"example/image:1",
		"example/image:2",
		1,
	)
	resource.Sync = "OutOfSync"
	result, err := projectComponentComparison(t.Context(), resource, item)
	if err != nil {
		t.Fatal(err)
	}
	for _, ignored := range []string{"dnsPolicy", "resourceVersion", "imagePullPolicy"} {
		if strings.Contains(result.Diff, ignored) ||
			!strings.Contains(result.LiveYAML, ignored) {
			t.Fatalf("expected %s only in Live YAML", ignored)
		}
	}
	assertComponentManifestText(
		t, result.Diff, "name: web", "-      - image: example/image:1",
		"+      - image: example/image:2",
	)
	resource.Sync = "Synced"
	result, err = projectComponentComparison(t.Context(), resource, item)
	if err != nil || result.Diff != "" || result.DiffUnavailable {
		t.Fatalf("synced resource has a diff: %v", err)
	}
}

func TestComponentManifestDriftWithOmittedDesiredMap(t *testing.T) {
	resource := componentManifestResource
	resource.Sync = "OutOfSync"
	live := `{"apiVersion":"apps/v1","kind":"Deployment","metadata":{
		"name":"web","namespace":"application",
		"labels":{"owned":"old","other-controller":"keep"}}}`
	desired := `{"apiVersion":"apps/v1","kind":"Deployment","metadata":{"name":"web"}}`
	item := componentManifestItem(resource, live, desired)
	item.PredictedLive = strings.Replace(live, `"owned":"old",`, "", 1)
	result, err := projectComponentComparison(t.Context(), resource, item)
	if err != nil {
		t.Fatal(err)
	}
	assertComponentManifestText(t, result.Diff, "-    owned: old")
	if strings.Contains(result.Diff, "other-controller") ||
		!strings.Contains(result.LiveYAML, "other-controller: keep") {
		t.Fatal("diff showed removal of a preserved label")
	}
}

func TestComponentManifestDriftOmitsIgnoredLabels(t *testing.T) {
	resource := componentManifestResource
	resource.Sync = "OutOfSync"
	live := `{"apiVersion":"apps/v1","kind":"Deployment","metadata":{
		"name":"web","namespace":"application"}}`
	desired := strings.Replace(
		live,
		`"namespace":"application"`,
		`"namespace":"application","labels":{"managed":"new","ignored":"keep"}`,
		1,
	)
	item := componentManifestItem(resource, live, desired)
	item.PredictedLive = strings.Replace(desired, `,"ignored":"keep"`, "", 1)
	result, err := projectComponentComparison(t.Context(), resource, item)
	if err != nil {
		t.Fatal(err)
	}
	assertComponentManifestText(t, result.Diff, "+    managed: new")
	if strings.Contains(result.Diff, "ignored:") ||
		!strings.Contains(result.DesiredYAML, "ignored: keep") {
		t.Fatal("diff showed a label ArgoCD ignored")
	}
}

func TestComponentManifestDriftKeepsNullAndIgnoresNestedLabel(t *testing.T) {
	resource := componentManifestResource
	resource.Sync = "OutOfSync"
	normalized := `{"apiVersion":"apps/v1","kind":"Deployment","metadata":{
		"name":"web","namespace":"application"}}`
	live := strings.Replace(normalized, `"namespace":"application"`,
		`"namespace":"application","labels":null`, 1)
	desired := strings.Replace(live, `"labels":null`,
		`"labels":{"managed":"new","ignored":"keep"}`, 1)
	item := componentManifestItem(resource, live, desired)
	item.NormalizedLive = normalized
	item.PredictedLive = strings.Replace(desired, `,"ignored":"keep"`, "", 1)
	result, err := projectComponentComparison(t.Context(), resource, item)
	if err != nil {
		t.Fatal(err)
	}
	assertComponentManifestText(
		t,
		result.Diff,
		"-  labels: null",
		"+    managed: new",
	)
	if strings.Contains(result.Diff, "ignored:") {
		t.Fatal("diff showed a label ArgoCD ignored")
	}
}

func TestComponentManifestDriftMatchesNamedListMembership(t *testing.T) {
	resource := componentManifestResource
	resource.Sync = "OutOfSync"
	live := `{"apiVersion":"apps/v1","kind":"Deployment","metadata":{
		"name":"web","namespace":"application"},"spec":{"template":{"spec":{
			"containers":[{"name":"app","image":"example/app:1","imagePullPolicy":"IfNotPresent"}]}}}}`
	const sidecar = `},{"name":"sidecar","image":"example/sidecar:1"}]`
	predicted := strings.Replace(live, `"}]`, `"`+sidecar, 1)
	desired := strings.Replace(
		predicted,
		`,"imagePullPolicy":"IfNotPresent"`,
		"",
		1,
	)
	item := componentManifestItem(resource, live, desired)
	item.PredictedLive = predicted
	result, err := projectComponentComparison(t.Context(), resource, item)
	if err != nil {
		t.Fatal(err)
	}
	assertComponentManifestText(
		t,
		result.Diff,
		"name: sidecar",
		"image: example/sidecar:1",
	)
	if strings.Contains(result.Diff, "imagePullPolicy") ||
		strings.Contains(result.Diff, "name: app") ||
		strings.Contains(result.DesiredYAML, "imagePullPolicy") {
		t.Fatal("adding a container changed the existing container's defaults")
	}
}

func TestComponentManifestDriftKeepsExplicitEmptyMap(t *testing.T) {
	resource := componentManifestResource
	resource.Sync = "OutOfSync"
	empty := `{"apiVersion":"apps/v1","kind":"Deployment","metadata":{
		"name":"web","namespace":"application","labels":{}}}`
	populated := strings.Replace(
		empty,
		`"labels":{}`,
		`"labels":{"managed":"new"}`,
		1,
	)
	for _, tc := range []struct {
		live, desired, want string
	}{
		{populated, empty, "+  labels: {}"},
		{empty, populated, "-  labels: {}"},
	} {
		item := componentManifestItem(resource, tc.live, tc.desired)
		result, err := projectComponentComparison(t.Context(), resource, item)
		if err != nil {
			t.Fatal(err)
		}
		assertComponentManifestText(t, result.Diff, tc.want, "managed: new")
	}
}

func TestComponentManifestDriftKeepsExplicitEmptyList(t *testing.T) {
	resource := componentManifestResource
	resource.Sync = "OutOfSync"
	empty := `{"apiVersion":"apps/v1","kind":"Deployment","metadata":{
		"name":"web","namespace":"application"},"spec":{"template":{"spec":{
			"containers":[{"name":"app","env":[]}]}}}}`
	populated := strings.Replace(empty, `"env":[]`,
		`"env":[{"name":"VISIBLE","value":"sensitive-env"}]`, 1)
	for _, tc := range []struct {
		live, desired, sign string
	}{
		{populated, empty, "+"},
		{empty, populated, "-"},
	} {
		item := componentManifestItem(resource, tc.live, tc.desired)
		result, err := projectComponentComparison(t.Context(), resource, item)
		if err != nil {
			t.Fatal(err)
		}
		assertComponentManifestText(
			t,
			result.Diff,
			tc.sign+"      - env: []",
			"name: VISIBLE",
		)
	}
}

func TestComponentManifestComparisonLimits(t *testing.T) {
	for _, live := range []string{
		strings.Repeat(" ", maxComponentManifestBytes+1),
		componentManifestLive + ` {"sensitive-trailing":true}`,
	} {
		item := componentManifestItem(
			componentManifestResource,
			live,
			componentManifestDesired,
		)
		result, err := projectComponentComparison(
			t.Context(),
			componentManifestResource,
			item,
		)
		if !errors.Is(err, ErrUnavailable) || result != (ComponentManifest{}) {
			t.Fatalf(
				"invalid input returned a partial comparison or wrong error: %v",
				err,
			)
		}
	}
	large := strings.Replace(
		componentManifestLive,
		`"replicas":4`,
		`"replicas":4,"lines":[`+
			strings.Repeat(`"x",`, maxComponentDiffLines)+`"y"]`,
		1,
	)
	item := componentManifestItem(
		componentManifestResource,
		large,
		componentManifestDesired,
	)
	result, err := projectComponentComparison(
		t.Context(),
		componentManifestResource,
		item,
	)
	if err != nil || !result.DiffUnavailable || result.Diff != "" ||
		!strings.Contains(result.LiveYAML, "replicas: 4") ||
		!strings.Contains(result.DesiredYAML, "replicas: 6") {
		t.Fatalf("large diff obscured YAML: %v", err)
	}
}

func TestComponentManifestComparisonCancellation(t *testing.T) {
	client, _ := fixtureClient(t, func(http.ResponseWriter, *http.Request) {
		t.Error("canceled context sent a request")
	})
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	result, err := client.ReadComponentManifestComparison(
		ctx,
		componentManifestResource,
	)
	if !errors.Is(err, context.Canceled) || result != (ComponentManifest{}) {
		t.Fatalf(
			"canceled request returned a comparison or wrong error: %v",
			err,
		)
	}
}

func componentManifestItem(
	resource Resource,
	live, desired string,
) componentManagedResource {
	return componentManagedResource{
		Group: resource.Group, Kind: resource.Kind, Namespace: resource.Namespace,
		Name: resource.Name, LiveState: live, TargetState: desired,
		NormalizedLive: live, PredictedLive: desired,
	}
}

func writeComponentManifestItems(
	t *testing.T, w http.ResponseWriter, items ...componentManagedResource,
) {
	t.Helper()
	type wire struct {
		componentManagedResource
		Diff string `json:"diff"`
	}
	reply := struct {
		Items []wire `json:"items"`
	}{}
	for _, item := range items {
		item.NormalizedLive = strings.ReplaceAll(
			item.NormalizedLive, `"name":"Authorization",`, "",
		)
		reply.Items = append(reply.Items, wire{
			componentManagedResource: item,
			Diff:                     "sensitive-raw-diff",
		})
	}
	if err := json.NewEncoder(w).Encode(reply); err != nil {
		t.Error(err)
	}
}

func assertComponentManifestText(t *testing.T, actual string, want ...string) {
	t.Helper()
	if strings.Contains(actual, "sensitive-") {
		t.Fatal("projected comparison leaked protected data")
	}
	for _, value := range want {
		if !strings.Contains(actual, value) {
			t.Errorf("projected comparison missing %q", value)
		}
	}
}
