package artifact

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
)

func TestTerraformDiffSeparatesChangedRedactedAndUnchanged(t *testing.T) {
	raw := []byte(`{
		"format_version": "1.2",
		"resource_changes": [{
			"address": "aws_instance.web",
			"change": {
				"actions": ["update"],
				"before": {
					"ami": "ami-123",
					"instance_type": "t3.small",
					"password": "old-secret-value",
					"tags": {
						"env": "prod",
						"app.kubernetes.io/name": "web-v1",
						"legacy": "remove-me"
					},
					"root_block_device": [
						{"volume_size": 20, "volume_type": "gp3", "encrypted": true}
					]
				},
				"after": {
					"ami": "ami-123",
					"instance_type": "t3.medium",
					"password": "new-secret-value",
					"tags": {
						"env": "prod",
						"app.kubernetes.io/name": "web-v2",
						"owner": "platform"
					},
					"root_block_device": [
						{"volume_size": 50, "volume_type": "gp3", "encrypted": true}
					]
				},
				"before_sensitive": {"password": true},
				"after_sensitive": {"password": true},
				"after_unknown": {"arn": true}
			}
		}]
	}`)

	preview, err := TerraformPreviewReader(strings.NewReader(string(raw)), nil)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(preview.Resources) != 1 {
		t.Fatalf("expected 1 resource, got %d", len(preview.Resources))
	}
	res := preview.Resources[0]
	if res.ChangedCount != 6 || res.RedactedCount != 1 ||
		res.UnchangedCount != 4 {
		t.Fatalf(
			"counts=(%d,%d,%d) attrs=%+v",
			res.ChangedCount,
			res.RedactedCount,
			res.UnchangedCount,
			res.Attributes,
		)
	}

	byPath := make(map[string]TerraformAttributeChange, len(res.Attributes))
	for _, attr := range res.Attributes {
		byPath[attr.Path] = attr
	}

	// Changed attributes
	if got := byPath["arn"]; got.Action != TerraformAttributeAdd ||
		got.After != `"(known after apply)"` {
		t.Fatalf("arn=%+v", got)
	}
	if got := byPath["instance_type"]; got.Action != TerraformAttributeUpdate ||
		got.Before != `"t3.small"` || got.After != `"t3.medium"` {
		t.Fatalf("instance_type=%+v", got)
	}
	if got := byPath[`tags["app.kubernetes.io/name"]`]; got.Action != TerraformAttributeUpdate ||
		got.Before != `"web-v1"` ||
		got.After != `"web-v2"` {
		t.Fatalf("dotted tag=%+v", got)
	}
	if got := byPath["tags.legacy"]; got.Action != TerraformAttributeRemove ||
		got.Before != `"remove-me"` {
		t.Fatalf("tags.legacy=%+v", got)
	}
	if got := byPath["tags.owner"]; got.Action != TerraformAttributeAdd ||
		got.After != `"platform"` {
		t.Fatalf("tags.owner=%+v", got)
	}
	if got := byPath["root_block_device[0].volume_size"]; got.Action != TerraformAttributeUpdate ||
		got.Before != "20" ||
		got.After != "50" {
		t.Fatalf("volume_size=%+v", got)
	}

	// Masked password must never be counted as confirmed unchanged.
	if got := byPath["password"]; got.Action != TerraformAttributeRedacted ||
		got.Value != `"[REDACTED]"` {
		t.Fatalf("password=%+v", got)
	}

	// Confirmed unchanged non-redacted attributes
	for _, unchangedPath := range []string{
		"ami",
		"tags.env",
		"root_block_device[0].encrypted",
		"root_block_device[0].volume_type",
	} {
		got, ok := byPath[unchangedPath]
		if !ok || got.Action != TerraformAttributeUnchanged || got.Value == "" {
			t.Fatalf("expected unchanged %s, got %+v", unchangedPath, got)
		}
	}

	encoded, err := json.Marshal(preview)
	if err != nil {
		t.Fatal(err)
	}
	for _, secret := range []string{"old-secret-value", "new-secret-value"} {
		if strings.Contains(string(encoded), secret) {
			t.Fatalf("secret %q leaked into review output", secret)
		}
	}
}

func TestTerraformDiffMaskedSecretsAreIndistinguishable(t *testing.T) {
	rotated := `{"format_version":"1.2","resource_changes":[{"address":"example.secret","change":{"actions":["update"],"before":{"nested":{"keep":"same","token":"secret-a"}},"after":{"nested":{"keep":"same","token":"secret-b"}},"before_sensitive":{"nested":{"token":true}},"after_sensitive":{"nested":{"token":true}}}}]}`
	same := `{"format_version":"1.2","resource_changes":[{"address":"example.secret","change":{"actions":["update"],"before":{"nested":{"keep":"same","token":"secret-a"}},"after":{"nested":{"keep":"same","token":"secret-a"}},"before_sensitive":{"nested":{"token":true}},"after_sensitive":{"nested":{"token":true}}}}]}`

	p1, err := TerraformPreviewReader(strings.NewReader(rotated), nil)
	if err != nil {
		t.Fatal(err)
	}
	p2, err := TerraformPreviewReader(strings.NewReader(same), nil)
	if err != nil {
		t.Fatal(err)
	}
	b1, err := json.Marshal(p1)
	if err != nil {
		t.Fatal(err)
	}
	b2, err := json.Marshal(p2)
	if err != nil {
		t.Fatal(err)
	}
	if string(b1) != string(b2) {
		t.Fatalf("redacted diff revealed whether secret changed:\n%s\nvs\n%s",
			b1, b2)
	}
	res := p1.Resources[0]
	if res.ChangedCount != 0 || res.RedactedCount != 1 ||
		res.UnchangedCount != 1 {
		t.Fatalf("unexpected counts: %+v", res)
	}
}

func TestTerraformDiffCreateDeleteNoOpAndOmitted(t *testing.T) {
	large := `"` + strings.Repeat("secret-blob", 7000) + `"`
	raw := `{"format_version":"1.2","resource_changes":[` +
		`{"address":"example.create","change":{"actions":["create"],"after":{"a":1,"b":"two"},"after_sensitive":false}},` +
		`{"address":"example.delete","change":{"actions":["delete"],"before":{"x":"gone"},"before_sensitive":false}},` +
		`{"address":"example.noop","change":{"actions":["no-op"],"before":{"k":"same"},"after":{"k":"same"},"before_sensitive":false,"after_sensitive":false}},` +
		`{"address":"example.empty","change":{"actions":["create"]}},` +
		`{"address":"example.omitted","change":{"actions":["update"],"before":{"k":"v"},"after":` + large + `,"before_sensitive":false,"after_sensitive":false}}` +
		`]}`

	preview, err := TerraformPreviewReader(strings.NewReader(raw), nil)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(preview.Resources) != 5 {
		t.Fatalf("expected 5 resources, got %d", len(preview.Resources))
	}

	c := preview.Resources[0]
	if c.ChangedCount != 2 || c.RedactedCount != 0 || c.UnchangedCount != 0 ||
		c.Attributes[0].Action != TerraformAttributeAdd {
		t.Fatalf("create=%+v", c)
	}

	d := preview.Resources[1]
	if d.ChangedCount != 1 || d.RedactedCount != 0 || d.UnchangedCount != 0 ||
		d.Attributes[0].Action != TerraformAttributeRemove {
		t.Fatalf("delete=%+v", d)
	}

	n := preview.Resources[2]
	if n.ChangedCount != 0 || n.RedactedCount != 0 || n.UnchangedCount != 1 ||
		n.Attributes[0].Action != TerraformAttributeUnchanged {
		t.Fatalf("noop=%+v", n)
	}

	e := preview.Resources[3]
	if e.ChangedCount != 0 || e.RedactedCount != 0 || e.UnchangedCount != 0 ||
		len(e.Attributes) != 0 {
		t.Fatalf("empty=%+v", e)
	}

	o := preview.Resources[4]
	if o.ChangedCount != 0 || o.RedactedCount != 0 || o.UnchangedCount != 0 ||
		len(o.Attributes) != 0 || o.After != terraformOmitted {
		t.Fatalf("omitted=%+v", o)
	}
}

func TestTerraformDiffScrubsReleaseSecretsAndHandlesSlices(t *testing.T) {
	raw := []byte(`{
		"format_version": "1.2",
		"resource_changes": [{
			"address": "example.list",
			"change": {
				"actions": ["update"],
				"before": {"cidrs": ["10.0.1.0/24"], "note": "keep my-release-secret"},
				"after": {"cidrs": ["10.0.1.0/24", "10.0.2.0/24"], "note": "keep my-release-secret"},
				"before_sensitive": false,
				"after_sensitive": false
			}
		}]
	}`)

	preview, err := TerraformPreviewReader(
		strings.NewReader(string(raw)),
		[]string{"my-release-secret"},
	)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	res := preview.Resources[0]
	if res.ChangedCount != 1 || res.RedactedCount != 1 ||
		res.UnchangedCount != 0 {
		t.Fatalf("counts=(%d,%d,%d) attrs=%+v",
			res.ChangedCount, res.RedactedCount, res.UnchangedCount,
			res.Attributes)
	}
	if res.Attributes[0].Path != "cidrs" ||
		res.Attributes[0].Action != TerraformAttributeUpdate {
		t.Fatalf("cidrs=%+v", res.Attributes[0])
	}
	if res.Attributes[1].Path != "note" ||
		res.Attributes[1].Action != TerraformAttributeRedacted ||
		strings.Contains(res.Attributes[1].Value, "my-release-secret") ||
		!strings.Contains(res.Attributes[1].Value, "[REDACTED]") {
		t.Fatalf("note=%+v", res.Attributes[1])
	}
}

func TestTerraformDiffWideMapFallsBackWithinBudget(t *testing.T) {
	parentKey := strings.Repeat("k", 460)
	var beforeEntries, afterEntries []string
	for i := range 2500 {
		beforeEntries = append(beforeEntries, fmt.Sprintf(`"a%d":1`, i))
		afterEntries = append(afterEntries, fmt.Sprintf(`"a%d":2`, i))
	}
	raw := fmt.Sprintf(
		`{"format_version":"1.2","resource_changes":[{"address":"example.wide","change":{"actions":["update"],"before":{"%s":{%s}},"after":{"%s":{%s}},"before_sensitive":false,"after_sensitive":false}}]}`,
		parentKey,
		strings.Join(beforeEntries, ","),
		parentKey,
		strings.Join(afterEntries, ","),
	)

	preview, err := TerraformPreviewReader(strings.NewReader(raw), nil)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(preview.Resources) != 1 {
		t.Fatalf("expected 1 resource, got %d", len(preview.Resources))
	}
	res := preview.Resources[0]
	if len(res.Attributes) != 0 || res.ChangedCount != 0 ||
		res.UnchangedCount != 0 {
		t.Fatalf("wide map did not fall back cleanly: len=%d counts=(%d,%d)",
			len(res.Attributes), res.ChangedCount, res.UnchangedCount)
	}
	encoded, err := json.Marshal(preview)
	if err != nil {
		t.Fatal(err)
	}
	if len(encoded) > previewTextBytes {
		t.Fatalf(
			"wide map preview exceeded 1 MiB budget: %d bytes",
			len(encoded),
		)
	}
}

func TestTerraformDiffMaskedKeyClassifiedRedacted(t *testing.T) {
	raw := `{"format_version":"1.2","resource_changes":[{"address":"example.tags","change":{"actions":["update"],"before":{"tags":{"key-secret-old":"same","env":"prod"}},"after":{"tags":{"key-secret-new":"same","env":"prod"}},"before_sensitive":false,"after_sensitive":false}}]}`
	preview, err := TerraformPreviewReader(
		strings.NewReader(raw),
		[]string{"key-secret-old", "key-secret-new"},
	)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	res := preview.Resources[0]
	if res.ChangedCount != 0 || res.RedactedCount != 1 ||
		res.UnchangedCount != 1 {
		t.Fatalf("counts=(%d,%d,%d) attrs=%+v",
			res.ChangedCount, res.RedactedCount, res.UnchangedCount,
			res.Attributes)
	}
	byPath := make(map[string]TerraformAttributeChange, len(res.Attributes))
	for _, attr := range res.Attributes {
		byPath[attr.Path] = attr
	}
	if got := byPath[`tags["[REDACTED]"]`]; got.Action != TerraformAttributeRedacted ||
		got.Value != `"same"` {
		t.Fatalf("masked key=%+v", got)
	}
	if got := byPath["tags.env"]; got.Action != TerraformAttributeUnchanged ||
		got.Value != `"prod"` {
		t.Fatalf("tags.env=%+v", got)
	}
}

func TestTerraformDiffDeleteWithEmptyAfterUnknownMap(t *testing.T) {
	// Real `terraform show -json` emits after:null, after_sensitive:false,
	// after_unknown:{} on deleted resources.
	raw := `{"format_version":"1.2","resource_changes":[{"address":"terraform_data.removed","change":{"actions":["delete"],"before":{"id":"abc","input":{"message":"bye","token":"secret"}},"after":null,"after_unknown":{},"before_sensitive":{"input":{"token":true}},"after_sensitive":false}}]}`
	preview, err := TerraformPreviewReader(strings.NewReader(raw), nil)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	res := preview.Resources[0]
	if res.After != "null" || res.ChangedCount != 2 || res.RedactedCount != 0 ||
		res.UnchangedCount != 0 {
		t.Fatalf("delete=%+v", res)
	}
	byPath := make(map[string]TerraformAttributeChange, len(res.Attributes))
	for _, attr := range res.Attributes {
		byPath[attr.Path] = attr
	}
	if got := byPath["input"]; got.Action != TerraformAttributeRemove ||
		!strings.Contains(got.Before, `"bye"`) ||
		!strings.Contains(got.Before, `"[REDACTED]"`) ||
		strings.Contains(got.Before, "secret") {
		t.Fatalf("input=%+v", got)
	}
}
