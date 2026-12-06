package argocd

import (
	"testing"

	"go.yaml.in/yaml/v3"
)

func TestResolveHelmValuesPreservesTypesAndStructure(t *testing.T) {
	const yamlInput = `replicas: ${COUNT}
port: "${COUNT}"
enabled: ${ENABLED}
image: "app:${COUNT}"
label: "${LABEL}"
items:
  - "${EMPTY}"
  - "${LITERAL}"
`
	const label = "line one\nother: changes structure"
	resolved, err := resolveHelmValues([]byte(yamlInput),
		map[string]string{
			"COUNT": "3", "ENABLED": "false", "LABEL": label,
			"EMPTY": "", "LITERAL": "${COUNT}",
		}, nil)
	if err != nil {
		t.Fatal(err)
	}
	var got map[string]any
	if err := yaml.Unmarshal(resolved, &got); err != nil {
		t.Fatal(err)
	}
	if len(got) != 6 || got["replicas"] != 3 || got["port"] != "3" ||
		got["enabled"] != false || got["image"] != "app:3" ||
		got["label"] != label {
		t.Fatalf("resolution changed values or structure: %#v", got)
	}
	items, ok := got["items"].([]any)
	if !ok || len(items) != 2 || items[0] != "" || items[1] != "${COUNT}" {
		t.Fatalf("substitution was not single-pass: %#v", items)
	}
}

func TestHelmValueMappingsWithInlineReferences(t *testing.T) {
	const input = `image:
  tag: latest
replicas: 1
containers:
  - name: "${UNDEFINED}"
annotations:
  example.com/foo: default
settings: {<<: {mode: stable}}
labels: {"<<": literal}
stage: "${STAGE}"
`
	mappings := []HelmValueMapping{
		{Path: "image.tag", Variable: "TAG"},
		{Path: "replicas", Variable: "COUNT"},
		{Path: "containers[0].name", Variable: "NAME"},
		{Path: `annotations.example\.com/foo`, Variable: "ANNOTATION"},
		{Path: "labels.<<", Variable: "LITERAL_MERGE"},
	}
	if err := ValidateHelmValueMappings(mappings); err != nil {
		t.Fatal(err)
	}
	variables := map[string]string{
		"TAG": "off", "COUNT": "2", "NAME": "${STAGE}",
		"ANNOTATION": "some value\nother: key", "STAGE": "test",
		"LITERAL_MERGE": "new-literal",
	}
	got, err := resolveHelmValues([]byte(input), variables, mappings)
	if err != nil {
		t.Fatal(err)
	}
	var values struct {
		Image       map[string]any
		Replicas    any
		Containers  []map[string]any
		Annotations map[string]string
		Settings    map[string]string
		Labels      map[string]string
		Stage       string
	}
	if err := yaml.Unmarshal(got, &values); err != nil {
		t.Fatal(err)
	}
	if values.Image["tag"] != "off" || values.Replicas != 2 ||
		len(
			values.Containers,
		) != 1 || values.Containers[0]["name"] != "${STAGE}" ||
		values.Annotations["example.com/foo"] != "some value\nother: key" ||
		values.Settings["mode"] != "stable" ||
		values.Labels["<<"] != "new-literal" ||
		values.Stage != "test" {
		t.Fatalf("resolved values = %#v", values)
	}
	for _, path := range []string{
		"containers[1].name", "image", "absent", "settings.<<.mode",
	} {
		if _, err := resolveHelmValues([]byte(input), variables,
			[]HelmValueMapping{{Path: path, Variable: "TAG"}}); err == nil {
			t.Fatalf("accepted a mapping to %s", path)
		}
	}
	if _, err := resolveHelmValues([]byte(input), variables,
		[]HelmValueMapping{{Path: "replicas", Variable: "TAG"}}); err == nil {
		t.Fatal("accepted a string for an integer")
	}
}
