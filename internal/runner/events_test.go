package runner_test

import (
	"context"
	"database/sql"
	"durpdeploy/internal/testutil"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"durpdeploy/internal/db"
	"durpdeploy/internal/events"
	"durpdeploy/internal/migrate"
	"durpdeploy/internal/repository"
	"durpdeploy/internal/runner"
	"durpdeploy/internal/secret"
)

type recordingNotifier struct {
	events []events.Event
}

func (r *recordingNotifier) Name() string { return "recording" }

func (r *recordingNotifier) Notify(
	ctx context.Context,
	event events.Event,
) (bool, error) {
	r.events = append(r.events, event)
	return false, nil
}

func setupRunnerHarness(
	t *testing.T,
) (*repository.Repository, *runner.DeploymentRunner, *recordingNotifier) {
	t.Helper()
	t.Setenv("DURPDEPLOY_EXECUTION_BOUNDARY", "development")
	binDir := t.TempDir()
	podman := "#!/bin/sh\n" + testutil.FakePodmanStageVolume + `
case "$3" in
info) printf '{"host":{"security":{"rootless":true}}}';;
ps) ;;
rm) ;;
inspect) printf 'true\n';;
exec)
  case "$*" in
    *"tar -cf"*) tar -cf - --files-from /dev/null;;
    *"sh -c"*) cat >/dev/null;;
  esac;;
create) printf '%s' "$API_TOKEN" > "$(dirname "$0")/api-token";;
run|start)
  for arg do case "$arg" in --detach) exit 0;; esac; done
  if [ "$3" = start ]; then API_TOKEN=$(cat "$(dirname "$0")/api-token"); fi
  script=$(cat)
  case "$script" in
    *"exit 1"*) exit 1;;
    *"Write-Output ok"*) printf 'interpreter "pwsh" is not installed\n'; exit 127;;
    *"Write-Output hello"*) printf 'hello\n';;
    *"API_TOKEN"*) printf 'token %s\n' "$API_TOKEN";;
    *"print(1)"*) printf 'local-python\n' >> "$PODMAN_MARKER";;
    *"echo before >> "*) printf 'before\n' >> "$PODMAN_MARKER";;
    *"echo after >> "*) printf 'after\n' >> "$PODMAN_MARKER";;
  esac;;
esac
`
	if err := os.WriteFile(
		filepath.Join(binDir, "podman"),
		[]byte(podman),
		0o700,
	); err != nil {
		t.Fatal(err)
	}
	t.Setenv(
		"DURPDEPLOY_CONTAINER_URL",
		"unix:///run/podman/podman.sock",
	)
	t.Setenv("DURPDEPLOY_CONTAINER_NAMESPACE", "runner-tests")
	dbConn, err := migrate.Run(":memory:?_pragma=foreign_keys(1)")
	if err != nil {
		t.Fatalf("migrate: %v", err)
	}
	t.Cleanup(func() { testutil.Close(t, dbConn) })

	repo := repository.New(dbConn)
	box, err := secret.NewBox(make([]byte, 32))
	if err != nil {
		t.Fatal(err)
	}
	repo.SetSecretBox(box)
	rec := &recordingNotifier{}
	bus := events.NewBus(repo)
	bus.Register(rec)

	rnr := runner.NewWithPodmanBinaryForTest(
		repo, runner.NewLogBroker(), filepath.Join(binDir, "podman"),
	)
	rnr.SetEventBus(bus)
	return repo, rnr, rec
}

func addAgentInterpreter(
	t *testing.T,
	repo *repository.Repository,
	agentID, interpreter string,
) {
	t.Helper()
	if err := repo.Queries.ClearAgentStagingCapability(t.Context(), agentID); err != nil {
		t.Fatal(err)
	}
	if err := repo.Queries.AddAgentStagingCapability(t.Context(), agentID); err != nil {
		t.Fatal(err)
	}
	if _, err := repo.Queries.AddAgentInterpreter(
		t.Context(),
		db.AddAgentInterpreterParams{
			AgentID: agentID, Interpreter: interpreter,
		},
	); err != nil {
		t.Fatalf("add agent interpreter: %v", err)
	}
}

// TestRunner_PublishesStartedAndSucceededEvents: a deployment whose steps
// all succeed publishes deployment_started then deployment_succeeded, in
// that order.
func TestRunner_PublishesStartedAndSucceededEvents(t *testing.T) {
	ctx := context.Background()
	repo, rnr, rec := setupRunnerHarness(t)

	proj, err := repo.Queries.CreateProject(
		ctx,
		db.CreateProjectParams{Name: "p1"},
	)
	if err != nil {
		t.Fatalf("create project: %v", err)
	}
	env, err := repo.Queries.CreateEnvironment(
		ctx,
		db.CreateEnvironmentParams{Name: "prod"},
	)
	if err != nil {
		t.Fatalf("create environment: %v", err)
	}
	release, err := repo.Queries.CreateRelease(ctx, db.CreateReleaseParams{
		ProjectID: proj.ID,
		Version:   "v1",
		StepsJson: `[{"name":"bash","script_body":"echo bash",` +
			`"interpreter":"bash","sort_order":1,"timeout_seconds":5,` +
			`"max_retries":0,"container_image":"example.com/worker:1"},{"name":"python",` +
			`"script_body":"print('python')","interpreter":"python3",` +
			`"sort_order":2,"timeout_seconds":5,"max_retries":0,` +
			`"container_image":"example.com/worker:1"}]`,
	})
	if err != nil {
		t.Fatalf("create release: %v", err)
	}
	created, err := repo.CreateDeployment(ctx, db.CreateDeploymentParams{
		ReleaseID:     release.ID,
		EnvironmentID: env.ID,
		Status:        "pending",
	})
	if err != nil {
		t.Fatalf("create deployment: %v", err)
	}
	dep := created.Deployment

	rnr.Run(ctx, dep.ID, release.ID, env.ID)

	if len(rec.events) != 2 {
		t.Fatalf(
			"published events = %d, want 2 (started, succeeded); got %+v",
			len(rec.events),
			rec.events,
		)
	}
	if rec.events[0].Type != events.DeploymentStarted {
		t.Fatalf(
			"first event type = %q, want %q",
			rec.events[0].Type,
			events.DeploymentStarted,
		)
	}
	if rec.events[1].Type != events.DeploymentSucceeded {
		t.Fatalf(
			"second event type = %q, want %q",
			rec.events[1].Type,
			events.DeploymentSucceeded,
		)
	}
	for _, e := range rec.events {
		if e.ProjectID != proj.ID {
			t.Fatalf("event project id = %d, want %d", e.ProjectID, proj.ID)
		}
		if e.DeploymentID != dep.ID {
			t.Fatalf(
				"event deployment id = %d, want %d",
				e.DeploymentID,
				dep.ID,
			)
		}
	}

	rows, err := repo.Queries.ListNotificationEvents(ctx, 10)
	if err != nil {
		t.Fatalf("list notification events: %v", err)
	}
	if len(rows) != 2 {
		t.Fatalf("notification_events rows = %d, want 2", len(rows))
	}
}

// TestRunner_PublishesFailedEvent: a deployment whose step fails publishes
// deployment_started then deployment_failed.
func TestRunner_PublishesFailedEvent(t *testing.T) {
	ctx := context.Background()
	repo, rnr, rec := setupRunnerHarness(t)

	proj, err := repo.Queries.CreateProject(
		ctx,
		db.CreateProjectParams{Name: "p1"},
	)
	if err != nil {
		t.Fatalf("create project: %v", err)
	}
	env, err := repo.Queries.CreateEnvironment(
		ctx,
		db.CreateEnvironmentParams{Name: "prod"},
	)
	if err != nil {
		t.Fatalf("create environment: %v", err)
	}
	release, err := repo.Queries.CreateRelease(ctx, db.CreateReleaseParams{
		ProjectID: proj.ID,
		Version:   "v1",
		StepsJson: `[{"name":"step1","script_body":"exit 1","sort_order":1,"timeout_seconds":5,"max_retries":0,"container_image":"example.com/worker:1"}]`,
	})
	if err != nil {
		t.Fatalf("create release: %v", err)
	}
	created, err := repo.CreateDeployment(ctx, db.CreateDeploymentParams{
		ReleaseID:     release.ID,
		EnvironmentID: env.ID,
		Status:        "pending",
	})
	if err != nil {
		t.Fatalf("create deployment: %v", err)
	}
	dep := created.Deployment

	rnr.Run(ctx, dep.ID, release.ID, env.ID)

	if len(rec.events) != 2 {
		t.Fatalf(
			"published events = %d, want 2 (started, failed); got %+v",
			len(rec.events),
			rec.events,
		)
	}
	if rec.events[1].Type != events.DeploymentFailed {
		t.Fatalf(
			"second event type = %q, want %q",
			rec.events[1].Type,
			events.DeploymentFailed,
		)
	}
}

func TestRunner_MissingContainerInterpreterFailsClearly(t *testing.T) {
	ctx := context.Background()
	repo, rnr, _ := setupRunnerHarness(t)

	project, err := repo.Queries.CreateProject(
		ctx,
		db.CreateProjectParams{Name: "missing-interpreter"},
	)
	if err != nil {
		t.Fatal(err)
	}
	environment, err := repo.Queries.CreateEnvironment(
		ctx,
		db.CreateEnvironmentParams{Name: "test"},
	)
	if err != nil {
		t.Fatal(err)
	}
	release, err := repo.Queries.CreateRelease(ctx, db.CreateReleaseParams{
		ProjectID: project.ID, Version: "v1",
		StepsJson: `[{"name":"powershell","script_body":"Write-Output ok",` +
			`"interpreter":"pwsh","execution_target":"local",` +
			`"container_image":"example.com/no-pwsh:1"}]`,
	})
	if err != nil {
		t.Fatal(err)
	}
	created, err := repo.CreateDeployment(ctx, db.CreateDeploymentParams{
		ReleaseID: release.ID, EnvironmentID: environment.ID, Status: "pending",
	})
	if err != nil {
		t.Fatal(err)
	}

	rnr.Run(ctx, created.Deployment.ID, release.ID, environment.ID)

	deployment, err := repo.Queries.GetDeployment(ctx, created.Deployment.ID)
	if err != nil {
		t.Fatal(err)
	}
	if deployment.Status != "failed" {
		t.Fatalf("deployment status = %q, want failed", deployment.Status)
	}
	logs, err := repo.Queries.ListDeploymentLogsByDeployment(
		ctx,
		created.Deployment.ID,
	)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, log := range logs {
		if strings.Contains(log.Line, `interpreter "pwsh" is not installed`) {
			found = true
		}
	}
	if !found {
		t.Fatalf("deployment logs = %+v", logs)
	}
}

func TestRunner_LocalPwshStepExecutesAndLogs(t *testing.T) {
	ctx := context.Background()
	repo, rnr, _ := setupRunnerHarness(t)

	proj, err := repo.Queries.CreateProject(
		ctx,
		db.CreateProjectParams{Name: "pwsh-local"},
	)
	if err != nil {
		t.Fatal(err)
	}
	env, err := repo.Queries.CreateEnvironment(
		ctx,
		db.CreateEnvironmentParams{Name: "prod"},
	)
	if err != nil {
		t.Fatal(err)
	}
	release, err := repo.Queries.CreateRelease(ctx, db.CreateReleaseParams{
		ProjectID: proj.ID,
		Version:   "v1",
		StepsJson: `[{"name":"pwsh","script_body":"Write-Output hello",` +
			`"interpreter":"pwsh","sort_order":1,"timeout_seconds":5,` +
			`"max_retries":0,"container_image":"example.com/worker:1"}]`,
	})
	if err != nil {
		t.Fatal(err)
	}
	created, err := repo.CreateDeployment(ctx, db.CreateDeploymentParams{
		ReleaseID: release.ID, EnvironmentID: env.ID, Status: "pending",
	})
	if err != nil {
		t.Fatal(err)
	}

	rnr.Run(ctx, created.Deployment.ID, release.ID, env.ID)

	deployment, err := repo.Queries.GetDeployment(ctx, created.Deployment.ID)
	if err != nil {
		t.Fatal(err)
	}
	if deployment.Status != "succeeded" {
		t.Fatalf("deployment status = %q, want succeeded", deployment.Status)
	}
	logs, err := repo.Queries.ListDeploymentLogsByDeployment(
		ctx,
		created.Deployment.ID,
	)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, log := range logs {
		if strings.Contains(log.Line, "hello") {
			found = true
		}
	}
	if !found {
		t.Fatalf("pwsh output missing from logs = %+v", logs)
	}
}

func TestRunner_FailsWhenNoAgentSupportsInterpreter(t *testing.T) {
	ctx := context.Background()
	repo, rnr, _ := setupRunnerHarness(t)

	project, err := repo.Queries.CreateProject(
		ctx,
		db.CreateProjectParams{Name: "remote-interpreter"},
	)
	if err != nil {
		t.Fatal(err)
	}
	environment, err := repo.Queries.CreateEnvironment(
		ctx,
		db.CreateEnvironmentParams{Name: "test"},
	)
	if err != nil {
		t.Fatal(err)
	}
	release, err := repo.Queries.CreateRelease(ctx, db.CreateReleaseParams{
		ProjectID: project.ID, Version: "v1",
		StepsJson: `[{"name":"python","script_body":"print('ok')",` +
			`"interpreter":"python3","execution_target":"agent"}]`,
	})
	if err != nil {
		t.Fatal(err)
	}
	created, err := repo.CreateDeployment(ctx, db.CreateDeploymentParams{
		ReleaseID: release.ID, EnvironmentID: environment.ID, Status: "pending",
	})
	if err != nil {
		t.Fatal(err)
	}

	rnr.Run(ctx, created.Deployment.ID, release.ID, environment.ID)

	deployment, err := repo.Queries.GetDeployment(ctx, created.Deployment.ID)
	if err != nil {
		t.Fatal(err)
	}
	if deployment.Status != "failed" {
		t.Fatalf("deployment status = %q, want failed", deployment.Status)
	}
	logs, err := repo.Queries.ListDeploymentLogsByDeployment(
		ctx,
		created.Deployment.ID,
	)
	if err != nil {
		t.Fatal(err)
	}
	if len(logs) != 3 || logs[0].StepState.String != "failed" ||
		logs[2].StepState.String != "waiting" ||
		!strings.Contains(
			logs[1].Line,
			`no compatible agents support interpreter "python3"`,
		) {
		t.Fatalf("deployment logs = %+v", logs)
	}
	runs, err := repo.Queries.ListRemoteStepRuns(
		ctx,
		db.ListRemoteStepRunsParams{
			DeploymentID: created.Deployment.ID, StepIndex: 0,
		},
	)
	if err != nil {
		t.Fatal(err)
	}
	if len(runs) != 0 {
		t.Fatalf("remote runs = %+v, want none", runs)
	}
}

// TestRunner_RemoteStepWithoutInterpreterDefaultsToBash: a release step
// decoded without an interpreter field is treated as bash — the no-agent
// failure message must report the bash default, not an empty interpreter.
func TestRunner_RemoteStepWithoutInterpreterDefaultsToBash(t *testing.T) {
	ctx := context.Background()
	repo, rnr, _ := setupRunnerHarness(t)

	project, err := repo.Queries.CreateProject(
		ctx,
		db.CreateProjectParams{Name: "legacy-interpreter"},
	)
	if err != nil {
		t.Fatal(err)
	}
	environment, err := repo.Queries.CreateEnvironment(
		ctx,
		db.CreateEnvironmentParams{Name: "test"},
	)
	if err != nil {
		t.Fatal(err)
	}
	release, err := repo.Queries.CreateRelease(ctx, db.CreateReleaseParams{
		ProjectID: project.ID, Version: "v1",
		StepsJson: `[{"name":"legacy","script_body":"echo hi",` +
			`"execution_target":"agent"}]`,
	})
	if err != nil {
		t.Fatal(err)
	}
	created, err := repo.CreateDeployment(ctx, db.CreateDeploymentParams{
		ReleaseID: release.ID, EnvironmentID: environment.ID, Status: "pending",
	})
	if err != nil {
		t.Fatal(err)
	}

	rnr.Run(ctx, created.Deployment.ID, release.ID, environment.ID)

	logs, err := repo.Queries.ListDeploymentLogsByDeployment(
		ctx,
		created.Deployment.ID,
	)
	if err != nil {
		t.Fatal(err)
	}
	if len(logs) != 3 || logs[0].StepState.String != "failed" ||
		logs[2].StepState.String != "waiting" ||
		!strings.Contains(
			logs[1].Line,
			`no compatible agents support interpreter "bash"`,
		) {
		t.Fatalf("deployment logs = %+v", logs)
	}
}

// TestRunner_RedactsSecretsInLocalPython3Logs: a secret release variable
// echoed by a local python3 step is scrubbed from the persisted log.
func TestRunner_RedactsSecretsInLocalPython3Logs(t *testing.T) {
	ctx := context.Background()
	repo, rnr, _ := setupRunnerHarness(t)

	proj, err := repo.Queries.CreateProject(
		ctx,
		db.CreateProjectParams{Name: "py-redaction"},
	)
	if err != nil {
		t.Fatal(err)
	}
	env, err := repo.Queries.CreateEnvironment(
		ctx,
		db.CreateEnvironmentParams{Name: "prod"},
	)
	if err != nil {
		t.Fatal(err)
	}
	release, err := repo.Queries.CreateRelease(ctx, db.CreateReleaseParams{
		ProjectID: proj.ID,
		Version:   "v1",
		StepsJson: `[{"name":"py","script_body":` +
			`"import os; print(os.environ['API_TOKEN'])",` +
			`"interpreter":"python3","execution_target":"local",` +
			`"sort_order":1,"timeout_seconds":5,"max_retries":0,` +
			`"container_image":"example.com/worker:1",` +
			`"variable_names":["API_TOKEN"]}]`,
	})
	if err != nil {
		t.Fatal(err)
	}
	box, err := secret.NewBox(make([]byte, 32))
	if err != nil {
		t.Fatal(err)
	}
	encrypted, err := box.Encrypt("s3cr3t-value")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := repo.Queries.CreateReleaseVariable(
		ctx,
		db.CreateReleaseVariableParams{
			ReleaseID: release.ID,
			Name:      "API_TOKEN",
			Value:     sql.NullString{String: encrypted, Valid: true},
			Secret:    1,
		},
	); err != nil {
		t.Fatal(err)
	}
	created, err := repo.CreateDeployment(ctx, db.CreateDeploymentParams{
		ReleaseID: release.ID, EnvironmentID: env.ID, Status: "pending",
	})
	if err != nil {
		t.Fatal(err)
	}

	rnr.Run(ctx, created.Deployment.ID, release.ID, env.ID)

	deployment, err := repo.Queries.GetDeployment(ctx, created.Deployment.ID)
	if err != nil {
		t.Fatal(err)
	}
	if deployment.Status != "succeeded" {
		t.Fatalf("deployment status = %q, want succeeded", deployment.Status)
	}
	logs, err := repo.Queries.ListDeploymentLogsByDeployment(
		ctx,
		created.Deployment.ID,
	)
	if err != nil {
		t.Fatal(err)
	}
	redacted := false
	for _, log := range logs {
		if strings.Contains(log.Line, "s3cr3t-value") {
			t.Fatal("a secret leaked into the deployment log")
		}
		if strings.Contains(log.Line, "token [REDACTED]") {
			redacted = true
		}
	}
	if !redacted {
		t.Fatal("redacted token marker missing from deployment logs")
	}
}
