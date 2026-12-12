package runner

import (
	"context"
	"database/sql"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"durpdeploy/internal/config"
	"durpdeploy/internal/db"
	"durpdeploy/internal/repository"
)

type containerEndpoint struct {
	kind            string
	binary          string
	url             string
	namespace       string
	dockerHubMirror string
	podmanAPI       *http.Client
	localPodman     bool
	sessionlessExec bool
}

var podmanNamespace = regexp.MustCompile(`^[a-zA-Z0-9_-]+$`)

func newContainerEndpoint() (containerEndpoint, error) {
	return newContainerEndpointWith("", "")
}

func newContainerEndpointWith(
	kindOverride, binaryOverride string,
) (containerEndpoint, error) {
	return newContainerEndpointWithLookup(
		kindOverride,
		binaryOverride,
		os.LookupEnv,
	)
}

func newContainerEndpointWithLookup(
	kindOverride, binaryOverride string, lookup config.Lookup,
) (containerEndpoint, error) {
	selected := lookup
	if kindOverride != "" {
		selected = func(key string) (string, bool) {
			if key == "DURPDEPLOY_CONTAINER_RUNTIME" {
				return kindOverride, true
			}
			return lookup(key)
		}
	}
	settings, err := LoadContainerConfig(selected)
	if err != nil {
		return containerEndpoint{}, err
	}
	if settings.Enabled == "false" {
		return containerEndpoint{}, fmt.Errorf("embedded agent is disabled")
	}
	kind := kindOverride
	if kind == "" {
		kind = settings.Runtime
	}
	if kind == "" {
		kind = detectContainerRuntime()
	}
	if kind != "docker" && kind != "podman" {
		return containerEndpoint{}, fmt.Errorf(
			"no supported container client is available",
		)
	}
	raw := settings.URL
	if raw == "" {
		if kind == "docker" {
			raw = os.Getenv("DOCKER_HOST")
		} else {
			raw = os.Getenv("CONTAINER_HOST")
		}
	}
	if err := validateContainerURL(raw); err != nil {
		return containerEndpoint{}, err
	}
	binary := binaryOverride
	if binary == "" {
		binary, err = exec.LookPath(kind)
		if err != nil {
			return containerEndpoint{}, fmt.Errorf(
				"find %s client: %w",
				kind,
				err,
			)
		}
	}
	endpoint := containerEndpoint{
		kind: kind, binary: binary, url: raw, namespace: settings.Namespace,
		dockerHubMirror: settings.DockerHubMirror,
	}
	if kind == "podman" && raw != "" && binaryOverride == "" {
		socket, _ := url.Parse(raw) // The container URL was validated above.
		client := newPodmanAPIClient(socket.Path)
		if supportsNativePodmanAPI(client) {
			endpoint.podmanAPI = client
		}
	} else if kind == "podman" && raw == "" && binaryOverride == "" {
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		info, err := endpoint.command(ctx, "info", "--format={{.Host.ServiceIsRemote}}").
			Output()
		endpoint.localPodman = err == nil &&
			strings.TrimSpace(string(info)) == "false"
		if endpoint.localPodman {
			help, err := endpoint.command(ctx, "exec", "--help").Output()
			endpoint.sessionlessExec = err == nil &&
				strings.Contains(string(help), "--no-session ")
		}
	}
	return endpoint, nil
}

// LoadContainerConfig validates application settings without contacting an
// engine. An unavailable engine can still leave remote execution available.
func LoadContainerConfig(lookup config.Lookup) (config.Container, error) {
	get := func(key string) string {
		value, _ := lookup(key)
		return value
	}
	rawEnabled := get("DURPDEPLOY_EMBEDDED_AGENT_ENABLED")
	if rawEnabled == "" {
		rawEnabled = config.Defaults().Container.Enabled
	}
	enabled, err := strconv.ParseBool(rawEnabled)
	if err != nil {
		return config.Container{}, fmt.Errorf(
			"DURPDEPLOY_EMBEDDED_AGENT_ENABLED must be true or false",
		)
	}
	mirror := get("DURPDEPLOY_DOCKERHUB_MIRROR")
	if err := config.ValidateDockerHubMirror(mirror); err != nil {
		return config.Container{}, err
	}
	if !enabled {
		return config.Container{
			Enabled: "false", DockerHubMirror: mirror,
		}, nil
	}
	kind := get("DURPDEPLOY_CONTAINER_RUNTIME")
	if kind != "" && kind != "docker" && kind != "podman" {
		return config.Container{}, fmt.Errorf(
			"DURPDEPLOY_CONTAINER_RUNTIME must be docker or podman",
		)
	}
	raw := get("DURPDEPLOY_CONTAINER_URL")
	namespace := get("DURPDEPLOY_CONTAINER_NAMESPACE")
	if namespace == "" {
		namespace = config.Defaults().Container.Namespace
	}
	if !podmanNamespace.MatchString(namespace) {
		return config.Container{}, fmt.Errorf(
			"DURPDEPLOY_CONTAINER_NAMESPACE contains invalid characters",
		)
	}
	if err := validateContainerURL(raw); err != nil {
		return config.Container{}, err
	}
	return config.Container{
		Enabled: "true", Runtime: kind, URL: raw, Namespace: namespace,
		DockerHubMirror: mirror,
	}, nil
}

func validateContainerURL(raw string) error {
	if raw == "" {
		return nil
	}
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "unix" || u.Host != "" ||
		u.User != nil || u.Opaque != "" || u.RawQuery != "" ||
		u.ForceQuery || u.Fragment != "" || !filepath.IsAbs(u.Path) {
		return fmt.Errorf(
			"DURPDEPLOY_CONTAINER_URL must be an absolute unix socket URL",
		)
	}
	return nil
}

func newPodmanEndpoint() (containerEndpoint, error) {
	return newContainerEndpointWith("podman", "")
}

func detectContainerRuntime() string {
	if os.Getenv("DOCKER_HOST") != "" {
		if _, err := exec.LookPath("docker"); err == nil {
			return "docker"
		}
	}
	if os.Getenv("CONTAINER_HOST") != "" {
		if _, err := exec.LookPath("podman"); err == nil {
			return "podman"
		}
	}
	for _, kind := range []string{"docker", "podman"} {
		if _, err := exec.LookPath(kind); err == nil {
			return kind
		}
	}
	return ""
}

func (p containerEndpoint) command(
	ctx context.Context, args ...string,
) *exec.Cmd {
	clientArgs := []string{}
	hostEnv := ""
	if p.localPodman {
		clientArgs = []string{"--remote=false"}
	}
	if p.url != "" {
		clientArgs = []string{"--host=" + p.url}
		hostEnv = "DOCKER_HOST=" + p.url
		if p.kind == "podman" {
			clientArgs = []string{"--remote", "--url=" + p.url}
			hostEnv = "CONTAINER_HOST=" + p.url
		}
	}
	cmd := exec.CommandContext(ctx, p.binary, append(clientArgs, args...)...)
	// Do not let inherited client configuration redirect execution.
	for _, entry := range os.Environ() {
		name, _, _ := strings.Cut(entry, "=")
		switch name {
		case "DOCKER_CONFIG",
			"DOCKER_CONTEXT",
			"DOCKER_HOST",
			"CONTAINER_CONNECTION",
			"CONTAINER_HOST":
			continue
		}
		cmd.Env = append(cmd.Env, entry)
	}
	if hostEnv != "" {
		cmd.Env = append(cmd.Env, hostEnv)
	}
	return cmd
}

func (p containerEndpoint) removeArgs(name string) []string {
	if p.kind == "docker" {
		return []string{"rm", "--force", "--volumes", name}
	}
	return []string{"rm", "--force", "--time=0", "--ignore", name}
}

func (p containerEndpoint) removalError(output []byte, err error) error {
	if err != nil && p.kind == "docker" &&
		strings.Contains(string(output), "No such container") {
		return nil
	}
	return err
}

func (p containerEndpoint) scope() string {
	return p.kind + ":" + p.namespace
}

func (p containerEndpoint) dockerHubImage(defaultImage string) string {
	return config.DockerHubImage(defaultImage, p.dockerHubMirror)
}

// NewWithPodmanBinaryForTest injects a fake client before startup reconciliation.
func NewWithPodmanBinaryForTest(
	repo *repository.Repository, broker *LogBroker, binary string,
) *DeploymentRunner {
	return newRunnerWithKind(repo, broker, "podman", binary)
}

// NewWithContainerBinaryForTest uses the configured runtime with a fake client.
func NewWithContainerBinaryForTest(
	repo *repository.Repository, broker *LogBroker, binary string,
) *DeploymentRunner {
	return newRunner(repo, broker, binary)
}

func newRunner(
	repo *repository.Repository, broker *LogBroker, testBinary string,
) *DeploymentRunner {
	return newRunnerWithKind(repo, broker, "", testBinary)
}

func newRunnerWithKind(
	repo *repository.Repository,
	broker *LogBroker,
	kind, testBinary string,
) *DeploymentRunner {
	endpoint, localErr := newContainerEndpointWithLookup(
		kind,
		testBinary,
		repo.StartupLookup,
	)
	r := &DeploymentRunner{
		repo:     repo,
		broker:   broker,
		cancels:  make(map[int64]context.CancelFunc),
		attempts: make(map[int64]string),
		engine:   endpoint,
		localErr: localErr,
		staging:  make(map[int64][]artifactStage),
	}
	if localErr == nil {
		r.localErr = r.reconcileAttempts()
	}
	return r
}

func (r *DeploymentRunner) reconcileAttempts() error {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	output, err := r.engine.command(ctx, "info").CombinedOutput()
	if err != nil {
		return fmt.Errorf(
			"check container runtime: %w: %s",
			err,
			strings.TrimSpace(string(output)),
		)
	}
	pending, err := r.pendingSocketCreates(ctx)
	if err != nil {
		return fmt.Errorf("check outstanding runtime creates: %w", err)
	}
	output, err = r.engine.command(ctx, "ps", "--all", "--quiet",
		"--filter=label=io.durpdeploy.namespace="+r.engine.scope()).Output()
	if err != nil {
		return fmt.Errorf("list orphaned attempts: %w", err)
	}
	for _, id := range strings.Fields(string(output)) {
		protected, err := r.protectsContainer(ctx, id, pending)
		if err != nil {
			return err
		}
		if protected {
			continue
		}
		if output, err := r.engine.command(ctx, r.engine.removeArgs(id)...).
			CombinedOutput(); err != nil {
			return fmt.Errorf(
				"remove orphaned attempt %s: %w: %s",
				id,
				err,
				strings.TrimSpace(string(output)),
			)
		}
	}
	if err := r.reconcileStageClaims(ctx, pending); err != nil {
		return err
	}
	if err := r.reconcileArtifactVolumes(ctx, pending); err != nil {
		return err
	}
	if r.repo != nil {
		if err := r.CleanupArtifactGateImages(ctx); err != nil {
			return err
		}
	}
	if r.repo != nil {
		var recovered []db.Deployment
		if err := r.repo.WithQueueMaintenanceTx(
			ctx,
			func(ctx context.Context, q *db.Queries) error {
				var err error
				recovered, err = q.ConfirmContainerCleanup(ctx,
					db.ConfirmContainerCleanupParams{
						Now: sql.NullInt64{
							Int64: time.Now().Unix(), Valid: true,
						},
						Namespace: sql.NullString{
							String: r.engine.scope(), Valid: true,
						},
					})
				if err != nil {
					return err
				}
				return repository.RecordStartupRecovery(ctx, q, recovered,
					repository.RecoveryCleanupConfirmed)
			},
		); err != nil {
			return fmt.Errorf("confirm container cleanup: %w", err)
		}
		repository.WarnStartupRecovery(recovered,
			repository.RecoveryCleanupConfirmed)
	}
	return nil
}
