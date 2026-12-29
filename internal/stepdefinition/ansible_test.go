package stepdefinition

import (
	"crypto/ed25519"
	"crypto/rand"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"

	"golang.org/x/crypto/ssh"
)

func TestDecodeAnsibleInvalidJSON(t *testing.T) {
	for _, raw := range []string{`{`, `{"unknown":true}`, `{} {}`, `{} !`} {
		if _, err := DecodeAnsible(raw); !errors.Is(err, ErrInvalidAnsible) {
			t.Errorf("DecodeAnsible(%q) = %v, want ErrInvalidAnsible", raw, err)
		}
	}
}

func testAnsible(t *testing.T) Ansible {
	t.Helper()
	public, _, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	key, err := ssh.NewPublicKey(public)
	if err != nil {
		t.Fatal(err)
	}
	return Ansible{
		Playbook:       "- hosts: all\n  tasks:\n    - ansible.builtin.ping:\n",
		Inventory:      "all:\n  children:\n    web:\n      hosts:\n        node1:\n          ansible_host: 192.0.2.1\n          ansible_port: 22\n          ansible_user: deploy\n    database:\n      hosts:\n        node2: {}\n",
		SSHKeyVariable: "SSH_KEY", KnownHosts: "192.0.2.1 " + string(ssh.MarshalAuthorizedKey(key)),
		ExtraVars: map[string]string{
			"message": "DEPLOY_MESSAGE",
		}, Tags: []string{"deploy"}, Limit: []string{"web"},
	}
}

func TestAnsibleDefinition(t *testing.T) {
	a := testAnsible(t)
	targets, err := a.Targets()
	if err != nil || !reflect.DeepEqual(targets, []string{"node1"}) {
		t.Fatalf("targets=%v: %v", targets, err)
	}
	a.Limit = nil
	targets, err = a.Targets()
	if err != nil || !reflect.DeepEqual(targets, []string{"node1", "node2"}) {
		t.Fatalf("targets=%v: %v", targets, err)
	}
	for name, mutate := range map[string]func(*Ansible){
		"invalid YAML":        func(a *Ansible) { a.Playbook = "[broken" },
		"multiple documents":  func(a *Ansible) { a.Playbook += "---\n[]\n" },
		"wrong playbook root": func(a *Ansible) { a.Playbook = "tasks: []" },
		"aliases":             func(a *Ansible) { a.Playbook = "- hosts: &target all\n  name: *target" },
		"duplicate keys":      func(a *Ansible) { a.Playbook = "- hosts: all\n  hosts: other" },
		"oversized":           func(a *Ansible) { a.Inventory = strings.Repeat("a", 256*1024+1) },
		"node budget":         func(a *Ansible) { a.Playbook = "- tasks:\n" + strings.Repeat("    - debug: x\n", 400) },
		"plugin":              func(a *Ansible) { a.Inventory = "plugin: aws_ec2" },
		"templated address": func(a *Ansible) {
			a.Inventory = "all:\n  hosts:\n    node:\n      ansible_host: '{{ lookup(\"env\", \"HOME\") }}'"
		},
		"connection override": func(a *Ansible) { a.Inventory = "all:\n  hosts:\n    node:\n      ansible_connection: local" },
		"option injection":    func(a *Ansible) { a.Tags = []string{"--extra-vars=bad"} },
		"pattern limit":       func(a *Ansible) { a.Limit = []string{"web:!node1"} },
		"unknown limit":       func(a *Ansible) { a.Limit = []string{"absent"} },
		"host group collision": func(a *Ansible) {
			a.Inventory = "all:\n  hosts:\n    web: {}\n  children:\n    web:\n      hosts:\n        other: {}\n"
		},
		"reserved variable":         func(a *Ansible) { a.ExtraVars = map[string]string{"ansible_ssh_common_args": "SECRET"} },
		"invalid host verification": func(a *Ansible) { a.KnownHosts = "not a host key" },
	} {
		t.Run(name, func(t *testing.T) {
			a := testAnsible(t)
			mutate(&a)
			if _, err := a.Targets(); err == nil {
				t.Fatal("invalid configuration accepted")
			}
		})
	}
}

func TestAnsibleKnownHostsCompatibility(t *testing.T) {
	for name, newline := range map[string]string{"LF": "\n", "CRLF": "\r\n"} {
		for delimiter, separator := range map[string]string{"space": " ", "tab": "\t"} {
			t.Run(name+"/"+delimiter, func(t *testing.T) {
				a := testAnsible(t)
				key := strings.TrimSpace(a.KnownHosts)
				key = strings.Replace(key, " ", separator, 1)
				a.KnownHosts = "# deployment host" + newline +
					key + " deployment comment" + newline
				if _, err := a.Targets(); err != nil {
					t.Fatalf("conventional known_hosts rejected: %v", err)
				}
			})
		}
	}
}

func TestAnsibleKindBoundaries(t *testing.T) {
	a := testAnsible(t)
	valid := Definition{
		Kind:            AnsibleKind,
		Ansible:         &a,
		ContainerImage:  "example/ansible:1",
		ExecutionTarget: "local",
		NetworkMode:     "bridge",
	}
	if err := valid.ValidateKind(); err != nil {
		t.Fatal(err)
	}
	for _, mutate := range []func(*Definition){
		func(d *Definition) { d.Kind = "unknown" }, func(d *Definition) { d.Kind = Script },
		func(d *Definition) { d.ExecutionTarget = "agent" }, func(d *Definition) { d.AgentSelectors = []string{"ssh"} },
		func(d *Definition) { d.Interpreter = "bash" }, func(d *Definition) { d.ScriptBody = "echo injected" },
		func(d *Definition) { d.VariableNames = []string{"SECRET"} }, func(d *Definition) { d.NetworkMode = "" },
	} {
		d := valid
		mutate(&d)
		if err := d.ValidateKind(); err == nil {
			t.Fatal("invalid kind combination accepted")
		}
	}
	if err := (Definition{}).ValidateKind(); err != nil {
		t.Fatal("legacy script rejected", err)
	}
}

func TestAnsibleBundleValidation(t *testing.T) {
	a := testAnsible(t)
	a.PlaybookPath = "playbooks/site.yml"
	a.Files = map[string]string{
		"tasks/deploy.yml":         "- ansible.builtin.debug: {msg: ok}\n",
		"templates/app.conf.j2":    "value={{ message }}\n",
		"roles/app/tasks/main.yml": "- ansible.builtin.debug: {msg: role}\n",
		"vars/empty.yml":           "",
	}
	if _, err := a.Targets(); err != nil {
		t.Fatalf("valid bundle rejected: %v", err)
	}
	if !a.HasProjectBundle() ||
		a.EffectivePlaybookPath() != "playbooks/site.yml" {
		t.Fatalf("unexpected bundle metadata: has=%v path=%q",
			a.HasProjectBundle(), a.EffectivePlaybookPath())
	}

	tooMany := make(map[string]string, MaxAnsibleBundleFiles+1)
	for i := range MaxAnsibleBundleFiles + 1 {
		tooMany[fmt.Sprintf("f%c/x%03d.yml", 'a'+i%26, i)] = "x"
	}
	oversizedBundle := make(map[string]string, 9)
	for i := range 9 {
		oversizedBundle["part-"+string(rune('a'+i))+".txt"] = strings.Repeat(
			"a",
			MaxAnsibleBundleFileBytes,
		)
	}
	// Playbook + supporting files exactly at 2 MiB must pass; +1 byte must fail.
	exactBoundary := testAnsible(t)
	exactBoundary.PlaybookPath = "site.yml"
	exactBoundary.Files = make(map[string]string, 8)
	rem := MaxAnsibleBundleTotalBytes - len(exactBoundary.Playbook)
	for i := 0; rem > 0; i++ {
		chunk := min(rem, MaxAnsibleBundleFileBytes)
		exactBoundary.Files["part-"+string(rune('a'+i))+".txt"] = strings.Repeat(
			"a",
			chunk,
		)
		rem -= chunk
	}
	if _, err := exactBoundary.Targets(); err != nil {
		t.Fatalf("exact 2 MiB bundle (including playbook) rejected: %v", err)
	}
	overByOne := exactBoundary
	overByOne.Files = make(BundleFiles, len(exactBoundary.Files)+1)
	for k, v := range exactBoundary.Files {
		overByOne.Files[k] = v
	}
	overByOne.Files["extra.txt"] = "x"
	if _, err := overByOne.Targets(); err == nil {
		t.Fatal("2 MiB + 1 byte bundle (including playbook) accepted")
	}

	// Deeply nested 256 files exceeding 500 combined file+directory entries.
	tooManyEntries := make(BundleFiles, 200)
	for i := range 200 {
		tooManyEntries[fmt.Sprintf("roles/r%03d/tasks/setup/main.yml", i)] = "x"
	}

	// Strict JSON decoding rejects null map, null values, raw invalid UTF-8,
	// and lone UTF-16 surrogates in keys or values (even beside valid U+FFFD).
	for _, rawJSON := range []string{
		`{"playbook":"- hosts: all\n","inventory":"all: {hosts: {localhost: {}}}","connection":"local","files":null}`,
		`{"playbook":"- hosts: all\n","inventory":"all: {hosts: {localhost: {}}}","connection":"local","files":{"a.txt":null}}`,
		`{"playbook":"- hosts: all\n","inventory":"all: {hosts: {localhost: {}}}","connection":"local","files":{"a.txt":"\ud800"}}`,
		`{"playbook":"- hosts: all\n","inventory":"all: {hosts: {localhost: {}}}","connection":"local","files":{"a.txt":"\ufffd\ud800"}}`,
		`{"playbook":"- hosts: all\n","inventory":"all: {hosts: {localhost: {}}}","connection":"local","files":{"\ud800.txt":"ok"}}`,
		"{\"playbook\":\"- hosts: all\\n\",\"inventory\":\"all: {hosts: {localhost: {}}}\",\"connection\":\"local\",\"files\":{\"a.txt\":\"\xff\xfe\"}}",
	} {
		if _, err := DecodeAnsible(rawJSON); err == nil {
			t.Fatalf("invalid BundleFiles JSON accepted: %q", rawJSON)
		}
	}
	// Valid surrogate pair (emoji) and legitimate U+FFFD must decode cleanly.
	if decoded, err := DecodeAnsible(`{"playbook":"- hosts: all\n","inventory":"all: {hosts: {localhost: {}}}","connection":"local","files":{"a.txt":"\ud83d\ude00\ufffd"}}`); err != nil ||
		decoded.Files["a.txt"] != "😀\ufffd" {
		t.Fatalf("valid UTF-8 surrogate pair rejected: %+v %v", decoded, err)
	}

	for name, mutate := range map[string]func(*Ansible){
		"too many files and directories": func(a *Ansible) {
			a.Files = tooManyEntries
		},
		"playbook_path traversal": func(a *Ansible) { a.PlaybookPath = "../site.yml" },
		"playbook_path absolute":  func(a *Ansible) { a.PlaybookPath = "/site.yml" },
		"file path traversal":     func(a *Ansible) { a.Files = map[string]string{"../secret": "x"} },
		"file path absolute":      func(a *Ansible) { a.Files = map[string]string{"/etc/passwd": "x"} },
		"file path backslash":     func(a *Ansible) { a.Files = map[string]string{`tasks\a.yml`: "x"} },
		"file path colon":         func(a *Ansible) { a.Files = map[string]string{"tasks:a.yml": "x"} },
		"duplicate playbook_path": func(a *Ansible) {
			a.PlaybookPath = "site.yml"
			a.Files = map[string]string{"site.yml": "dup"}
		},
		"duplicate default playbook": func(a *Ansible) {
			a.PlaybookPath = ""
			a.Files = map[string]string{"playbook.yml": "dup"}
		},
		"file directory collision": func(a *Ansible) {
			a.Files = map[string]string{
				"roles":                    "file",
				"roles/app/tasks/main.yml": "nested",
			}
		},
		"playbook directory collision": func(a *Ansible) {
			a.PlaybookPath = "tasks"
			a.Files = map[string]string{"tasks/deploy.yml": "nested"}
		},
		"nul byte": func(a *Ansible) {
			a.Files = map[string]string{"files/bin": "abc\x00def"}
		},
		"invalid utf8": func(a *Ansible) {
			a.Files = map[string]string{"files/bad": string([]byte{0xff, 0xfe})}
		},
		"oversized single file": func(a *Ansible) {
			a.Files = map[string]string{"files/big.txt": strings.Repeat("a", MaxAnsibleBundleFileBytes+1)}
		},
		"too many files": func(a *Ansible) {
			a.Files = tooMany
		},
		"oversized total bundle": func(a *Ansible) {
			a.Files = oversizedBundle
		},
	} {
		t.Run(name, func(t *testing.T) {
			bad := testAnsible(t)
			mutate(&bad)
			if _, err := bad.Targets(); err == nil {
				t.Fatalf("invalid bundle case %q accepted", name)
			}
		})
	}
}

func TestDefinitionCloneDeepCopiesReferences(t *testing.T) {
	reqPrev := false
	checkMode := true
	orig := Definition{
		Kind:                    AnsibleKind,
		Name:                    "Deploy",
		AgentSelectors:          []string{"linux"},
		VariableNames:           []string{"ENV"},
		RequiresPreviousStaging: &reqPrev,
		Ansible: &Ansible{
			Playbook:     "- hosts: all\n  tasks: []\n",
			PlaybookPath: "site.yml",
			ExtraVars:    map[string]string{"k": "v"},
			Tags:         []string{"deploy"},
			Limit:        []string{"web"},
			Files:        BundleFiles{"tasks/a.yml": "a"},
			Check:        &checkMode,
		},
	}

	cloned := orig.Clone()
	cloned.AgentSelectors[0] = "changed"
	cloned.VariableNames[0] = "CHANGED"
	*cloned.RequiresPreviousStaging = true
	cloned.Ansible.PlaybookPath = "other.yml"
	cloned.Ansible.ExtraVars["k"] = "mutated"
	cloned.Ansible.Tags[0] = "mutated"
	cloned.Ansible.Limit[0] = "mutated"
	cloned.Ansible.Files["tasks/a.yml"] = "mutated"
	*cloned.Ansible.Check = false

	if orig.AgentSelectors[0] != "linux" ||
		orig.VariableNames[0] != "ENV" ||
		*orig.RequiresPreviousStaging ||
		orig.Ansible.PlaybookPath != "site.yml" ||
		orig.Ansible.ExtraVars["k"] != "v" ||
		orig.Ansible.Tags[0] != "deploy" ||
		orig.Ansible.Limit[0] != "web" ||
		orig.Ansible.Files["tasks/a.yml"] != "a" ||
		!*orig.Ansible.Check {
		t.Fatalf(
			"mutating clone affected original: %+v / %+v",
			orig,
			orig.Ansible,
		)
	}

	// Preserve nil vs non-nil empty slices/maps.
	empty := Definition{
		AgentSelectors: []string{},
		Ansible:        &Ansible{Files: BundleFiles{}},
	}.Clone()
	if empty.AgentSelectors == nil || empty.VariableNames != nil ||
		empty.Ansible.Files == nil || empty.Ansible.ExtraVars != nil {
		t.Fatalf("clone changed nil-ness: %+v / %+v", empty, empty.Ansible)
	}
}
