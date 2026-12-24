package runner

import (
	"archive/tar"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"path"
	"slices"
	"strings"
	"time"

	"durpdeploy/internal/stepdefinition"
	"golang.org/x/crypto/ssh"
)

const ansibleMount = "/ansible"
const ansibleStagingBytes = 8 << 20
const ansibleStagingNodes = 512

const ansibleSSHArgs = "-F /dev/null -o BatchMode=yes -o StrictHostKeyChecking=yes -o UserKnownHostsFile=/ansible/known_hosts -o GlobalKnownHostsFile=/dev/null -o IdentitiesOnly=yes -o IdentityAgent=none -o ForwardAgent=no -o ProxyCommand=none -o ProxyJump=none -o ControlMaster=no"

func ansibleEnvironmentArgs(a *stepdefinition.Ansible) []string {
	args := []string{
		"--env=ANSIBLE_CONFIG=/ansible/ansible.cfg",
		"--env=ANSIBLE_NOCOLOR=1",
		"--env=ANSIBLE_LOG_PATH=",
		"--env=SSH_AUTH_SOCK=", "--env=SSH_AGENT_PID=",
		"--env=HTTP_PROXY=", "--env=HTTPS_PROXY=", "--env=ALL_PROXY=",
		"--env=http_proxy=", "--env=https_proxy=", "--env=all_proxy=",
	}
	if a == nil || a.Connection != "local" {
		args = append(args,
			"--env=ANSIBLE_HOST_KEY_CHECKING=True",
			"--env=ANSIBLE_PRIVATE_KEY_FILE=/ansible/id_key",
			"--env=ANSIBLE_SSH_ARGS="+ansibleSSHArgs,
			"--env=ANSIBLE_SSH_COMMON_ARGS=",
			"--env=ANSIBLE_SSH_EXTRA_ARGS=",
		)
	}
	return args
}

type ansibleAttempt struct {
	stage artifactStage
	args  []string
	input []byte
}

func (p containerEndpoint) importAnsibleInputs(
	ctx context.Context,
	prepared ansibleAttempt,
) error {
	fail := errors.New("stage Ansible inputs failed")
	if p.podmanAPI == nil {
		cmd := p.command(ctx, "volume", "import", prepared.stage.volume, "-")
		cmd.Stdin = bytes.NewReader(prepared.input)
		if err := cmd.Run(); err != nil {
			return fail
		}
		return nil
	}
	if !p.podmanPost(
		ctx,
		"volumes/"+prepared.stage.volume+"/import",
		bytes.NewReader(prepared.input),
	) {
		return fail
	}
	return nil
}

func (r *DeploymentRunner) prepareAnsibleAttempt(
	ctx context.Context,
	request localStepAttempt,
) (ansibleAttempt, error) {
	var prepared ansibleAttempt
	if err := stepdefinition.Definition(request.step).
		ValidateKind(); err != nil {
		return prepared, err
	}
	a := request.step.Ansible
	encoded, err := request.ansibleExtraVariables()
	if err != nil {
		return prepared, err
	}
	cfg := ansibleConfig
	if a.Connection == "local" {
		cfg = ansibleLocalConfig
	}
	files := map[string]string{
		"inventory.yml": a.Inventory,
		"vars.json":     string(encoded),
	}
	playbookArg := ansibleMount + "/playbook.yml"
	if a.HasProjectBundle() {
		playbookRel := "project/" + a.EffectivePlaybookPath()
		files[playbookRel] = a.Playbook
		for relPath, body := range a.Files {
			files["project/"+relPath] = body
		}
		playbookArg = ansibleMount + "/" + playbookRel
		cfg = ansibleBundleConfig(cfg)
	} else {
		files["playbook.yml"] = a.Playbook
	}
	files["ansible.cfg"] = cfg
	if a.Connection != "local" {
		key, err := r.ansibleSSHKey(ctx, request)
		if err != nil {
			return prepared, err
		}
		files["id_key"] = key
		files["known_hosts"] = a.KnownHosts
	}
	archive, err := ansibleArchive(files)
	if err != nil {
		return prepared, err
	}
	// A single-use Podman workload can pin both tmpfs mounts before its
	// entrypoint starts. Its input bundle then needs no helper container.
	workloadMount := request.handoff.volume != "" &&
		request.handoff.keeper == ""
	prepared.stage, err = r.createStage(
		ctx,
		request.deploymentID,
		ansibleMount,
		!workloadMount,
	)
	if err != nil {
		return prepared, err
	}
	if workloadMount {
		prepared.input = archive
	} else {
		command := r.engine.command(
			ctx,
			"exec",
			"--interactive",
			prepared.stage.keeper,
			"tar",
			"-xf",
			"-",
			"-C",
			ansibleMount,
		)
		command.Stdin = bytes.NewReader(archive)
		// Helper diagnostics must not echo private input.
		if err := command.Run(); err != nil {
			return prepared, errors.New("stage Ansible inputs failed")
		}
	}
	targets, err := a.Targets()
	if err != nil {
		return prepared, err
	}
	prepared.args = []string{
		playbookArg,
		"--inventory",
		"/ansible/inventory.yml",
		"--extra-vars",
		"@/ansible/vars.json",
		"--limit",
		strings.Join(targets, ","),
	}
	if a.Connection == "local" {
		prepared.args = append(prepared.args, "--connection", "local")
	}
	if len(a.Tags) != 0 {
		prepared.args = append(
			prepared.args,
			"--tags",
			strings.Join(a.Tags, ","),
		)
	}
	if a.Check != nil && *a.Check {
		prepared.args = append(prepared.args, "--check")
	}
	return prepared, nil
}

func (r *DeploymentRunner) ansibleSSHKey(
	ctx context.Context,
	request localStepAttempt,
) (string, error) {
	a := request.step.Ansible
	variablesSnapshot, err := r.repo.ListDeploymentVariables(
		ctx,
		request.deploymentID,
	)
	if err != nil {
		return "", err
	}
	deployment, err := r.repo.Queries.GetDeployment(ctx, request.deploymentID)
	if err != nil {
		return "", err
	}
	resolved, err := ResolveDeploymentVariables(variablesSnapshot, deployment)
	if err != nil {
		return "", err
	}
	secret := false
	for _, variable := range resolved {
		if variable.Name == a.SSHKeyVariable {
			secret = variable.Secret
		}
	}
	if !secret {
		return "", errors.New(
			"SSH credential must be secret in the accepted variable snapshot",
		)
	}
	key, exists := request.environment[a.SSHKeyVariable]
	if !exists {
		return "", errors.New(
			"SSH credential is unavailable in the accepted variable snapshot",
		)
	}
	if _, err := ssh.ParsePrivateKey([]byte(key)); err != nil {
		return "", errors.New(
			"SSH credential must contain a valid unencrypted private key",
		)
	}
	// OpenSSH requires the final newline that pasted credentials can omit.
	key = strings.TrimSpace(key) + "\n"
	return key, nil
}
func (request localStepAttempt) ansibleExtraVariables() ([]byte, error) {
	variables := make(map[string]string, len(request.step.Ansible.ExtraVars))
	for target, source := range request.step.Ansible.ExtraVars {
		value, exists := request.ansibleVariable(source)
		if !exists {
			return nil, fmt.Errorf(
				"mapped variable %q is unavailable",
				source,
			)
		}
		variables[target] = value
	}
	return json.Marshal(variables)

}
func (request localStepAttempt) ansibleVariable(source string) (string, bool) {
	switch source {
	case "ARTIFACT_PATH":
		if request.artifact.volume != "" {
			return artifactMount, true
		}
	case "DURPDEPLOY_STAGE_DIR":
		if request.handoff.volume != "" {
			return deploymentStageMount, true
		}
	case "DURPDEPLOY_APPROVED_DIR":
		if request.approved.volume != "" {
			return approvedMount, true
		}
	}
	value, exists := request.environment[source]
	return value, exists
}

func ansibleBundleConfig(base string) string {
	return strings.Replace(
		base,
		"[defaults]\n",
		"[defaults]\nroles_path = /ansible/project/roles\n",
		1,
	)
}

func ansibleArchive(files map[string]string) ([]byte, error) {
	var buffer bytes.Buffer
	writer := tar.NewWriter(&buffer)
	names := make([]string, 0, len(files))
	dirs := make(map[string]struct{})
	for name := range files {
		if !fs.ValidPath(name) || name == "." {
			return nil, fmt.Errorf("invalid Ansible staging path %q", name)
		}
		names = append(names, name)
		for dir := path.Dir(name); dir != "." && dir != "/"; dir = path.Dir(dir) {
			dirs[dir] = struct{}{}
		}
	}
	if len(names)+len(dirs) > ansibleStagingNodes {
		return nil, errors.New(
			"ansible inputs exceed private staging entry limit",
		)
	}
	slices.Sort(names)
	for _, dir := range slices.Sorted(maps.Keys(dirs)) {
		if buffer.Len()+2048 > ansibleStagingBytes {
			return nil, errors.New(
				"ansible inputs exceed private staging capacity",
			)
		}
		if err := writer.WriteHeader(&tar.Header{
			Name:     dir + "/",
			Typeflag: tar.TypeDir,
			Mode:     0700,
			Uid:      65534,
			Gid:      65534,
		}); err != nil {
			return nil, err
		}
	}
	for _, name := range names {
		body := files[name]
		if len(body) > ansibleStagingBytes-buffer.Len()-2048 {
			return nil, errors.New(
				"ansible inputs exceed private staging capacity",
			)
		}
		if err := writer.WriteHeader(
			&tar.Header{
				Name: name,
				Size: int64(len(body)),
				Mode: 0600,
				Uid:  65534,
				Gid:  65534,
			},
		); err != nil {
			return nil, err
		}
		if _, err := writer.Write([]byte(body)); err != nil {
			return nil, err
		}
	}
	if err := writer.Close(); err != nil {
		return nil, err
	}
	if buffer.Len() > ansibleStagingBytes {
		return nil, errors.New(
			"ansible inputs exceed private staging capacity",
		)
	}
	return buffer.Bytes(), nil
}

// The existing staging registry retains ownership for shutdown reconciliation.
// Remove private inputs after each attempt, before retry or another step.
func (r *DeploymentRunner) cleanupAnsibleAttempt(
	deploymentID int64, stage artifactStage,
) error {
	if stage.volume == "" {
		return nil
	}
	r.mu.Lock()
	for _, owned := range r.staging[deploymentID] {
		if owned.volume == stage.volume && owned.creationUnconfirmed {
			stage.creationUnconfirmed = true
			break
		}
	}
	r.mu.Unlock()
	if stage.creationUnconfirmed {
		return errContainerCleanup
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	if stage.keeper != "" {
		if _, err := r.engine.removeContainer(ctx, stage.keeper); err != nil {
			return errContainerCleanup
		}
	}
	if err := r.engine.removeStageVolume(ctx, stage.volume); err != nil {
		return errors.Join(errContainerCleanup, err)
	}
	r.forgetStagingVolume(deploymentID, stage.volume)
	return nil
}

const ansibleConfig = `[defaults]
inventory = /ansible/inventory.yml
private_key_file = /ansible/id_key
host_key_checking = True
retry_files_enabled = False
local_tmp = /tmp/ansible-local
remote_tmp = ~/.ansible/tmp
interpreter_python = auto_silent
nocows = True
force_color = False
display_args_to_stdout = False
[inventory]
unparsed_is_failed = True
[ssh_connection]
ssh_args = ` + ansibleSSHArgs + `
`

const ansibleLocalConfig = `[defaults]
inventory = /ansible/inventory.yml
retry_files_enabled = False
local_tmp = /tmp/ansible-local
remote_tmp = /tmp/ansible-remote
interpreter_python = auto_silent
nocows = True
force_color = False
display_args_to_stdout = False
[inventory]
unparsed_is_failed = True
`
