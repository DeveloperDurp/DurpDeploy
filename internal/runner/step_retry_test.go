package runner

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"

	"durpdeploy/internal/artifact"
	"durpdeploy/internal/db"
	"durpdeploy/internal/migrate"
	"durpdeploy/internal/repository"
	"durpdeploy/internal/secret"
	"durpdeploy/internal/stepdefinition"
	"durpdeploy/internal/testutil"
)

const testRunnerPinnedImage = "docker.io/library/alpine@sha256:ce64758a109eb420d874a118f87920e625e12d3634e03b4a5573fd9f6e5d3507"

func TestRunDeploymentStepsLogsAllExcludedStepsWhenSelectedFails(t *testing.T) {
	conn, err := migrate.Run(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	repo := repository.New(conn)
	box, err := secret.NewBox(make([]byte, 32))
	if err != nil {
		t.Fatal(err)
	}
	repo.SetSecretBox(box)
	ctx := t.Context()

	project, err := repo.Queries.CreateProject(ctx, db.CreateProjectParams{
		Name: "Retry Log Failure Project",
	})
	if err != nil {
		t.Fatal(err)
	}
	env, err := repo.Queries.CreateEnvironment(ctx, db.CreateEnvironmentParams{
		Name: "prod",
	})
	if err != nil {
		t.Fatal(err)
	}
	stepsJSON, err := json.Marshal([]stepdefinition.Definition{
		{
			Kind:            "script",
			Name:            "Step A",
			ScriptBody:      "echo a",
			Interpreter:     "bash",
			ExecutionTarget: "local",
			ContainerImage:  testRunnerPinnedImage,
			NetworkMode:     "none",
		},
		{
			Kind:            "script",
			Name:            "Step B",
			ScriptBody:      "echo b",
			Interpreter:     "bash",
			ExecutionTarget: "local",
			ContainerImage:  testRunnerPinnedImage,
			NetworkMode:     "none",
		},
		{
			Kind:            "script",
			Name:            "Step C",
			ScriptBody:      "echo c",
			Interpreter:     "bash",
			ExecutionTarget: "local",
			ContainerImage:  testRunnerPinnedImage,
			NetworkMode:     "none",
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	rel, err := repo.Queries.CreateRelease(ctx, db.CreateReleaseParams{
		ProjectID: project.ID,
		Version:   "1.0.0",
		StepsJson: string(stepsJSON),
	})
	if err != nil {
		t.Fatal(err)
	}
	sourceRes, err := repo.CreateDeployment(ctx, db.CreateDeploymentParams{
		ReleaseID: rel.ID, EnvironmentID: env.ID, Status: "pending",
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := repo.CreateStepDeploymentLog(ctx, db.CreateStepDeploymentLogParams{
		DeploymentID: sourceRes.Deployment.ID,
		Line:         "Step failed.",
		StepIndex:    sql.NullInt64{Int64: 0, Valid: true},
		StepName:     sql.NullString{String: "Step A", Valid: true},
		StepState:    sql.NullString{String: "failed", Valid: true},
	}); err != nil {
		t.Fatal(err)
	}
	if err := repo.Queries.UpdateDeploymentStatus(
		ctx,
		db.UpdateDeploymentStatusParams{
			ID:         sourceRes.Deployment.ID,
			Status:     "failed",
			FinishedAt: sql.NullInt64{Int64: 1700000000, Valid: true},
		},
	); err != nil {
		t.Fatal(err)
	}

	child, err := repo.CreateDeploymentStepRetry(
		ctx,
		repository.DeploymentStepRetryRequest{
			SourceDeploymentID: sourceRes.Deployment.ID,
			StepIndex:          0,
		},
	)
	if err != nil {
		t.Fatal(err)
	}

	// Markers must already exist immediately after child creation (covers
	// pre-execution staging failures and pending/queued cancellations).
	checkExcludedMarkers := func(phase string) {
		t.Helper()
		logs, err := repo.Queries.ListDeploymentLogsByDeployment(
			ctx,
			child.Deployment.ID,
		)
		if err != nil {
			t.Fatal(err)
		}
		seen := map[int64]int{}
		for _, entry := range logs {
			if !entry.StepIndex.Valid {
				continue
			}
			if entry.StepIndex.Int64 == 1 || entry.StepIndex.Int64 == 2 {
				if entry.StepState.Valid {
					t.Fatalf(
						"%s: excluded step %d got state %q, want NULL",
						phase, entry.StepIndex.Int64, entry.StepState.String,
					)
				}
				if !strings.Contains(entry.Line, "outside_retry") {
					t.Fatalf(
						"%s: excluded step %d line = %q, want outside_retry",
						phase, entry.StepIndex.Int64, entry.Line,
					)
				}
				seen[entry.StepIndex.Int64]++
			}
		}
		if seen[1] != 1 || seen[2] != 1 {
			t.Fatalf(
				"%s: expected exactly 1 outside_retry log for steps 1 and 2, got %+v",
				phase,
				seen,
			)
		}
	}
	checkExcludedMarkers("after creation")

	started, err := repo.StartLocalDeployment(ctx, child.Deployment.ID)
	if err != nil {
		t.Fatalf("start local child deployment: %v", err)
	}
	if !started {
		t.Fatal("expected StartLocalDeployment to transition child to running")
	}

	r := New(repo, NewLogBroker())
	r.localErr = errors.New("local runtime unavailable")
	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()

	steps, included, targetAgents, err := r.loadDeploymentSteps(
		ctx,
		child.Deployment.ID,
		child.Deployment.AnsibleCheckMode,
	)
	if err != nil {
		t.Fatal(err)
	}
	run := &deploymentRun{
		deploymentRunClaim: deploymentRunClaim{
			deploymentID: child.Deployment.ID,
		},
		steps:        steps,
		included:     included,
		targetAgents: targetAgents,
	}

	ok := r.runDeploymentSteps(ctx, runCtx, cancel, run)
	if ok {
		t.Fatal(
			"expected selected step to fail when local runtime is unavailable",
		)
	}
	checkExcludedMarkers("after selected step failure")

	logs, err := repo.Queries.ListDeploymentLogsByDeployment(
		ctx,
		child.Deployment.ID,
	)
	if err != nil {
		t.Fatal(err)
	}
	step0Failed := false
	for _, entry := range logs {
		if entry.StepIndex.Valid && entry.StepIndex.Int64 == 0 &&
			entry.StepState.Valid && entry.StepState.String == "failed" {
			step0Failed = true
		}
	}
	if !step0Failed {
		t.Fatalf(
			"expected selected step 0 to record failed state on runtime error, logs=%+v",
			logs,
		)
	}
}

func TestStageArtifactSkipsLocalRuntimeWhenLocalStepsExcluded(t *testing.T) {
	conn, err := migrate.Run(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	repo := repository.New(conn)
	box, err := secret.NewBox(make([]byte, 32))
	if err != nil {
		t.Fatal(err)
	}
	repo.SetSecretBox(box)
	ctx := t.Context()

	var zipBuf bytes.Buffer
	zw := zip.NewWriter(&zipBuf)
	f, err := zw.Create("payload.txt")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.Write([]byte("remote-package")); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	zipBytes := zipBuf.Bytes()
	sum := sha256.Sum256(zipBytes)

	srv := testutil.PrivateHTTPSServer(
		t,
		http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			_, _ = w.Write(zipBytes)
		}),
	)
	t.Cleanup(srv.Close)
	repo.ArtifactClient = &artifact.Client{HTTP: srv.Client()}

	project, err := repo.Queries.CreateProject(ctx, db.CreateProjectParams{
		Name: "Mixed Packaged Remote Retry",
	})
	if err != nil {
		t.Fatal(err)
	}
	env, err := repo.Queries.CreateEnvironment(ctx, db.CreateEnvironmentParams{
		Name: "prod",
	})
	if err != nil {
		t.Fatal(err)
	}
	rel, err := repo.Queries.CreateRelease(ctx, db.CreateReleaseParams{
		ProjectID: project.ID,
		Version:   "1.0.0",
		StepsJson: `[]`,
	})
	if err != nil {
		t.Fatal(err)
	}
	// Seed in pending state so CreateDeploymentStep pre-start predicate inserts rows!
	dep, err := repo.Queries.CreateDeployment(ctx, db.CreateDeploymentParams{
		ReleaseID: rel.ID, EnvironmentID: env.ID, Status: "pending",
	})
	if err != nil {
		t.Fatal(err)
	}
	pkgRepo, err := repo.CreatePackageRepository(
		ctx,
		db.CreatePackageRepositoryParams{
			ProjectID:   project.ID,
			Name:        "local-feed",
			UrlTemplate: srv.URL + "/{version}.zip",
			AuthType:    "noauth",
		},
	)
	if err != nil {
		t.Fatal(err)
	}
	if err := repo.Queries.CreateReleaseArtifact(
		ctx,
		db.CreateReleaseArtifactParams{
			ReleaseID:     rel.ID,
			RepositoryID:  pkgRepo.ID,
			Url:           srv.URL + "/1.0.0.zip",
			Version:       "1.0.0",
			Sha256:        hex.EncodeToString(sum[:]),
			Size:          int64(len(zipBytes)),
			ResolutionKey: "1.0.0",
		},
	); err != nil {
		t.Fatal(err)
	}
	if err := repo.Queries.CopyReleaseArtifactToDeployment(
		ctx,
		db.CopyReleaseArtifactToDeploymentParams{
			DeploymentID: dep.ID,
			ReleaseID:    rel.ID,
		},
	); err != nil {
		t.Fatal(err)
	}
	rows0, err := repo.Queries.CreateDeploymentStep(
		ctx,
		db.CreateDeploymentStepParams{
			DeploymentID:    dep.ID,
			StepIndex:       0,
			Name:            "Excluded Local",
			ScriptBody:      "echo local",
			ExecutionTarget: "local",
			Interpreter:     "bash",
			SkipReason:      repository.StepSkipOutsideRetry,
			Kind:            "script",
		},
	)
	if err != nil || rows0 != 1 {
		t.Fatalf("insert excluded local step: rows=%d err=%v", rows0, err)
	}
	rows1, err := repo.Queries.CreateDeploymentStep(
		ctx,
		db.CreateDeploymentStepParams{
			DeploymentID:       dep.ID,
			StepIndex:          1,
			Name:               "Included Remote",
			ScriptBody:         "echo remote",
			ExecutionTarget:    "agent",
			AgentExecutionMode: "host",
			Interpreter:        "bash",
			Kind:               "script",
		},
	)
	if err != nil || rows1 != 1 {
		t.Fatalf("insert included remote step: rows=%d err=%v", rows1, err)
	}
	loadedSteps, err := repo.Queries.ListDeploymentSteps(ctx, dep.ID)
	if err != nil || len(loadedSteps) != 2 ||
		loadedSteps[0].Included != 0 || loadedSteps[1].Included != 1 {
		t.Fatalf(
			"unexpected seeded deployment steps: %+v err=%v",
			loadedSteps,
			err,
		)
	}

	localErr := errors.New("server docker socket unavailable")
	r := New(repo, NewLogBroker())
	r.localErr = localErr

	stage, err := r.stageArtifact(ctx, dep.ID)
	if err != nil {
		t.Fatalf(
			"stageArtifact failed on unavailable local runtime despite all local steps being excluded: %v",
			err,
		)
	}
	if stage.volume != "" || stage.keeper != "" {
		t.Fatalf(
			"remote-only staging unexpectedly created local volume: %+v",
			stage,
		)
	}
}
