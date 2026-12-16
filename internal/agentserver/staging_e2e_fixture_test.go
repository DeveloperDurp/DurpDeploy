//go:build e2e && agentstaging

package agentserver_test

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"durpdeploy/internal/auth"
	startupconfig "durpdeploy/internal/config"
	"durpdeploy/internal/db"
	"durpdeploy/internal/events"
	"durpdeploy/internal/handler"
	"durpdeploy/internal/runner"
	"durpdeploy/internal/secret"
	"durpdeploy/internal/server"
	"durpdeploy/internal/testutil/sqlitefixture"

	agentstate "github.com/DeveloperDurp/durpdeploy-agent/state"
	agenttls "github.com/DeveloperDurp/durpdeploy-agent/transport"
	"github.com/robfig/cron/v3"
)

type stagingE2E struct {
	f             agentFixture
	app           *httptest.Server
	token         string
	directories   []string
	notifications <-chan events.Event
	agentLogs     map[string]string
}

func newStagingE2E(t *testing.T) *stagingE2E {
	return newStagingE2EWithRuntime(t, "")
}

func newStagingE2EWithRuntime(t *testing.T, runtimeBinary string) *stagingE2E {
	return newStagingE2EWithTransfers(t, runtimeBinary, nil)
}

func newStagingE2EWithTransfers(
	t *testing.T, runtimeBinary string, wrap func(http.Handler) http.Handler,
) *stagingE2E {
	return newStagingE2EConfigured(t, stagingFixtureConfig{
		runtimeBinary: runtimeBinary, wrap: wrap, serverContainers: true,
	})
}

type stagingFixtureConfig struct {
	runtimeBinary    string
	wrap             func(http.Handler) http.Handler
	serverContainers bool
	mergeLimits      *startupconfig.MergeLimits
	agentEnv         map[string][]string
}

func newStagingE2EConfigured(
	t *testing.T,
	config stagingFixtureConfig,
) *stagingE2E {
	t.Helper()
	if !config.serverContainers {
		t.Setenv("DURPDEPLOY_EMBEDDED_AGENT_ENABLED", "false")
	}
	binary := os.Getenv("DURPDEPLOY_AGENT_E2E_BINARY")
	if binary == "" {
		t.Fatal(
			"set DURPDEPLOY_AGENT_E2E_BINARY to the staging-capable agent binary",
		)
	}
	t.Setenv("DURPDEPLOY_CONTAINER_RUNTIME", "podman")
	t.Setenv("DURPDEPLOY_CONTAINER_URL", os.Getenv("AGENT_TEST_SOCKET"))
	t.Setenv(
		"DURPDEPLOY_CONTAINER_NAMESPACE",
		fmt.Sprintf("stage-e2e-%d", time.Now().UnixNano()),
	)
	var settings []startupconfig.Config
	if config.mergeLimits != nil {
		captured, err := startupconfig.LoadWithLookup(os.LookupEnv)
		if err != nil {
			t.Fatal(err)
		}
		captured.Limits.Merge = *config.mergeLimits
		if err := captured.Limits.Validate(); err != nil {
			t.Fatal(err)
		}
		settings = append(settings, captured)
	}
	conn := sqlitefixture.Open(t, filepath.Join(t.TempDir(), "stage.db"), "")
	f := buildAgentFixture(t, conn, 0, nil, settings...)
	box, err := secret.NewBox(make([]byte, 32))
	if err != nil {
		t.Fatal(err)
	}
	f.repo.SetSecretBox(box)
	var r *runner.DeploymentRunner
	if config.runtimeBinary == "" {
		r = runner.New(f.repo, f.broker)
	} else {
		r = runner.NewWithPodmanBinaryForTest(
			f.repo,
			f.broker,
			config.runtimeBinary,
		)
	}
	t.Cleanup(r.KillAll)
	notifications := make(chan events.Event, 64)
	bus := events.NewBus(f.repo)
	bus.Register(stagingEventRecorder{notifications})
	r.SetEventBus(bus)
	if config.serverContainers && !r.ContainerRuntimeReady() {
		t.Fatal("server container runtime is required")
	}
	user, err := f.repo.Queries.CreateUser(
		t.Context(),
		db.CreateUserParams{
			Email:        "staging@test.local",
			Name:         "Staging E2E",
			PasswordHash: "unused",
			Role:         "admin",
		},
	)
	if err != nil {
		t.Fatal(err)
	}
	token, prefix, hash, err := auth.MintApiToken()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.repo.Queries.CreateApiToken(
		t.Context(),
		db.CreateApiTokenParams{
			ID:          "staging-e2e",
			UserID:      user.ID,
			Name:        "staging-e2e",
			TokenPrefix: prefix,
			TokenHash:   hash,
			Scope:       "global",
		},
	); err != nil {
		t.Fatal(err)
	}
	app := httptest.NewServer(
		server.NewRouter(
			f.repo,
			r,
			cron.NewParser(cron.Minute|cron.Hour|cron.Dom|cron.Month|cron.Dow),
			handler.NewAuthHandler(f.repo),
		),
	)
	t.Cleanup(app.Close)
	s := &stagingE2E{
		f: f, app: app, token: token, notifications: notifications,
		agentLogs: make(map[string]string),
	}
	if config.wrap != nil {
		f.server.Config.Handler = config.wrap(f.server.Config.Handler)
	}
	s.startStagingAgents(t, binary, config.agentEnv)
	return s
}

func (s *stagingE2E) startAgent(
	t *testing.T, binary, id, directory string, env ...string,
) {
	t.Helper()
	state, err := agentstate.New(
		s.f.server.URL,
		[]agenttls.Fingerprint{s.f.serverIdentity.Fingerprint},
		id,
	)
	if err != nil {
		t.Fatal(err)
	}
	if err := agentstate.NewStore(directory).Save(state); err != nil {
		t.Fatal(err)
	}
	command := exec.Command(binary)
	command.Env = append(os.Environ(), "LANG="+id)
	command.Env = append(
		command.Env,
		"DURPDEPLOY_AGENT_STATE_DIR="+directory,
		"DURPDEPLOY_AGENT_EXECUTION_BOUNDARY=service",
		"DURPDEPLOY_AGENT_VERSION=staging-e2e",
		"DURPDEPLOY_AGENT_CONTAINER_ENABLED=true",
		"DURPDEPLOY_AGENT_CONTAINER_RUNTIME=podman",
		"DURPDEPLOY_AGENT_CONTAINER_SOCKET="+os.Getenv("AGENT_TEST_SOCKET"),
	)
	command.Env = append(command.Env, env...)
	log, err := os.Create(filepath.Join(t.TempDir(), id+".log"))
	if err != nil {
		t.Fatal(err)
	}
	command.Stdout, command.Stderr = log, log
	s.agentLogs[id] = log.Name()
	if err := command.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := command.Process.Signal(syscall.SIGTERM); err != nil {
			t.Error(err)
		}
		if err := command.Wait(); err != nil {
			t.Error(err)
		}
		if err := log.Close(); err != nil {
			t.Error(err)
		}
		data, err := os.ReadFile(log.Name())
		if err != nil {
			t.Error(err)
		}
		if t.Failed() {
			t.Logf("agent %s: %s", id, data)
		}
	})
	s.directories = append(s.directories, directory)
}
