package runner

import (
	"archive/tar"
	"bytes"
	"io"
	"strings"
	"testing"

	"durpdeploy/internal/stepdefinition"
)

func TestAnsiblePrivateArchive(t *testing.T) {
	archive, err := ansibleArchive(
		map[string]string{
			"id_key":       "private-key-bytes",
			"vars.json":    "selected-secret",
			"playbook.yml": "[]",
		},
	)
	if err != nil {
		t.Fatal(err)
	}
	reader := tar.NewReader(bytes.NewReader(archive))
	count := 0
	for {
		header, err := reader.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		count++
		if header.Mode != 0600 || header.Uid != 65534 || header.Gid != 65534 {
			t.Fatal("unsafe staging permissions")
		}
	}
	if count != 3 {
		t.Fatal("missing staged inputs")
	}
	if _, err := ansibleArchive(map[string]string{"vars.json": strings.Repeat("x", ansibleStagingBytes)}); err == nil {
		t.Fatal("unbounded private staging")
	}
}

func TestAnsibleDoesNotExportEffectiveEnvironment(t *testing.T) {
	request := localStepAttempt{
		step: deploymentStep{Kind: stepdefinition.AnsibleKind},
		environment: map[string]string{
			"SELECTED":       "secret",
			"UNSELECTED":     "private",
			"ANSIBLE_CONFIG": "poison",
		},
	}
	environment, args, err := request.containerEnvironment()
	if err != nil {
		t.Fatal(err)
	}
	if len(environment) != 0 {
		t.Fatal("Ansible exported effective variables")
	}
	for _, arg := range args {
		for _, private := range []string{"secret", "private", "poison", "UNSELECTED"} {
			if strings.Contains(arg, private) {
				t.Fatal("private environment leaked to arguments")
			}
		}
	}
}

func TestAnsibleLocalEnvironment(t *testing.T) {
	request := localStepAttempt{
		step: deploymentStep{
			Kind:    stepdefinition.AnsibleKind,
			Ansible: &stepdefinition.Ansible{Connection: "local"},
		},
		environment: map[string]string{"UNSELECTED": "secret"},
	}
	environment, args, err := request.containerEnvironment()
	if err != nil || len(environment) != 0 {
		t.Fatal("local Ansible exported variables", err)
	}
	for _, arg := range args {
		if strings.Contains(arg, "id_key") ||
			strings.Contains(arg, "ANSIBLE_SSH") ||
			strings.Contains(arg, "secret") {
			t.Fatalf("unexpected local environment: %s", arg)
		}
	}
}

func TestAnsibleBundleArchiveAndConfig(t *testing.T) {
	cfg := ansibleBundleConfig(ansibleLocalConfig)
	if !strings.Contains(
		cfg,
		"[defaults]\nroles_path = /ansible/project/roles\n",
	) {
		t.Fatalf("roles_path not inserted under [defaults]: %s", cfg)
	}
	archive, err := ansibleArchive(map[string]string{
		"ansible.cfg":                      cfg,
		"inventory.yml":                    "all: {hosts: {localhost: {}}}\n",
		"vars.json":                        "{}",
		"project/site.yml":                 "- hosts: localhost\n",
		"project/tasks/deploy.yml":         "- ansible.builtin.debug: {msg: ok}\n",
		"project/roles/app/tasks/main.yml": "- ansible.builtin.debug: {msg: role}\n",
	})
	if err != nil {
		t.Fatal(err)
	}
	reader := tar.NewReader(bytes.NewReader(archive))
	dirs := map[string]bool{}
	files := map[string]bool{}
	for {
		header, err := reader.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		if header.Uid != 65534 || header.Gid != 65534 {
			t.Fatalf("unexpected ownership on %s: %d:%d",
				header.Name, header.Uid, header.Gid)
		}
		switch header.Typeflag {
		case tar.TypeDir:
			if header.Mode != 0700 {
				t.Fatalf("unsafe dir mode on %s: %o", header.Name, header.Mode)
			}
			dirs[header.Name] = true
		case tar.TypeReg:
			if header.Mode != 0600 {
				t.Fatalf("unsafe file mode on %s: %o", header.Name, header.Mode)
			}
			files[header.Name] = true
		}
	}
	for _, wantDir := range []string{
		"project/", "project/tasks/", "project/roles/",
		"project/roles/app/", "project/roles/app/tasks/",
	} {
		if !dirs[wantDir] {
			t.Fatalf("missing tar dir %s in %v", wantDir, dirs)
		}
	}
	if !files["project/site.yml"] ||
		!files["project/roles/app/tasks/main.yml"] {
		t.Fatalf("missing staged project files: %v", files)
	}
	for _, badPath := range []string{"../escape", "/abs/path", "."} {
		if _, err := ansibleArchive(map[string]string{badPath: "x"}); err == nil {
			t.Fatalf("invalid archive path %q accepted", badPath)
		}
	}
	tooManyArchiveEntries := make(map[string]string, ansibleStagingNodes+1)
	for i := range ansibleStagingNodes + 1 {
		tooManyArchiveEntries["project/f"+string(rune('0'+(i/100)%10))+string(rune('0'+(i/10)%10))+string(rune('0'+i%10))+".txt"] = "x"
	}
	if _, err := ansibleArchive(tooManyArchiveEntries); err == nil {
		t.Fatal("archive exceeding staging inode limit accepted")
	}
}
