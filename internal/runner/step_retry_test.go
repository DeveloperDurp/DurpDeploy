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

func seedRunnerRetryChild(
	t *testing.T, failStep int64,
) (*repository.Repository, db.Deployment) {
	t.Helper()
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
		Name: "Retry Test Project",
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
	noPrev := false
	def := func(name, script string) stepdefinition.Definition {
		return stepdefinition.Definition{
			Kind: "script", Name: name, ScriptBody: script,
			Interpreter: "bash", ExecutionTarget: "local",
			ContainerImage: testRunnerPinnedImage, NetworkMode: "none",
			RequiresPreviousStaging: &noPrev,
		}
	}
	stepsJSON, err := json.Marshal([]stepdefinition.Definition{
		def("Step A", "echo a"),
		def("Step B", "echo b"),
		def("Step C", "echo c"),
	})
	if err != nil {
		t.Fatal(err)
	}
	rel, err := repo.Queries.CreateRelease(ctx, db.CreateReleaseParams{
		ProjectID: project.ID, Version: "1.0.0", StepsJson: string(stepsJSON),
	})
	if err != nil {
		t.Fatal(err)
	}
	src, err := repo.CreateDeployment(ctx, db.CreateDeploymentParams{
		ReleaseID: rel.ID, EnvironmentID: env.ID, Status: "pending",
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := repo.CreateStepDeploymentLog(
		ctx, db.CreateStepDeploymentLogParams{
			DeploymentID: src.Deployment.ID, Line: "Step failed.",
			StepIndex: sql.NullInt64{Int64: failStep, Valid: true},
			StepName:  sql.NullString{String: "Failed Step", Valid: true},
			StepState: sql.NullString{String: "failed", Valid: true},
		},
	); err != nil {
		t.Fatal(err)
	}
	if err := repo.Queries.UpdateDeploymentStatus(
		ctx, db.UpdateDeploymentStatusParams{
			ID: src.Deployment.ID, Status: "failed",
			FinishedAt: sql.NullInt64{Int64: 1700000000, Valid: true},
		},
	); err != nil {
		t.Fatal(err)
	}
	child, err := repo.CreateDeploymentStepRetry(
		ctx, repository.DeploymentStepRetryRequest{
			SourceDeploymentID: src.Deployment.ID, StepIndex: failStep,
		},
	)
	if err != nil {
		t.Fatal(err)
	}
	return repo, child.Deployment
}

func TestRunDeploymentStepsLogsAllExcludedStepsWhenSelectedFails(t *testing.T) {
	ctx := t.Context()
	repo, child := seedRunnerRetryChild(t, 2)

	// Markers must already exist immediately after child creation (covers
	// pre-execution staging failures and pending/queued cancellations).
	checkExcludedMarkers := func(phase string) {
		t.Helper()
		logs, err := repo.Queries.ListDeploymentLogsByDeployment(
			ctx, child.ID,
		)
		if err != nil {
			t.Fatal(err)
		}
		seen := map[int64]int{}
		for _, entry := range logs {
			if !entry.StepIndex.Valid ||
				(entry.StepIndex.Int64 != 0 && entry.StepIndex.Int64 != 1) {
				continue
			}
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
		if seen[0] != 1 || seen[1] != 1 {
			t.Fatalf(
				"%s: expected 1 outside_retry log for steps 0 and 1, got %+v",
				phase, seen,
			)
		}
	}
	checkExcludedMarkers("after creation")

	started, err := repo.StartLocalDeployment(ctx, child.ID)
	if err != nil || !started {
		t.Fatalf(
			"start local child deployment: started=%v err=%v",
			started,
			err,
		)
	}

	r := New(repo, NewLogBroker())
	r.localErr = errors.New("local runtime unavailable")
	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()

	steps, included, targetAgents, err := r.loadDeploymentSteps(
		ctx, child.ID, child.AnsibleCheckMode,
	)
	if err != nil {
		t.Fatal(err)
	}
	run := &deploymentRun{
		deploymentRunClaim: deploymentRunClaim{deploymentID: child.ID},
		steps:              steps,
		included:           included,
		targetAgents:       targetAgents,
	}
	if r.runDeploymentSteps(ctx, runCtx, cancel, run) {
		t.Fatal("expected selected step to fail when local runtime unavailable")
	}
	checkExcludedMarkers("after selected step failure")

	logs, err := repo.Queries.ListDeploymentLogsByDeployment(ctx, child.ID)
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range logs {
		if entry.StepIndex.Valid && entry.StepIndex.Int64 == 2 &&
			entry.StepState.Valid && entry.StepState.String == "failed" {
			return
		}
	}
	t.Fatalf("expected step 2 to record failed state, logs=%+v", logs)
}

func TestLoadStepRetryStagingSkipsFollowingSteps(t *testing.T) {
	ctx := t.Context()
	repo, child := seedRunnerRetryChild(t, 1)
	if file, err := repo.LoadStepRetryStaging(ctx, child.ID, 2); err != nil ||
		file != nil {
		t.Fatalf("following staging = (%v, %v), want (nil, nil)", file, err)
	}
	if _, err := repo.LoadStepRetryStaging(ctx, child.ID, 0); !errors.Is(
		err, repository.ErrStepRetryUnreproducible,
	) {
		t.Fatalf("prior staging err = %v, want %v",
			err, repository.ErrStepRetryUnreproducible)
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
