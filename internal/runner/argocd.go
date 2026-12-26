package runner

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"time"

	"durpdeploy/internal/argocd"
	"durpdeploy/internal/db"
	"durpdeploy/internal/events"
	"durpdeploy/internal/repository"
	"durpdeploy/internal/verification"
)

const argoRequestTimeout = 20 * time.Second
const argoHealthTimeout = 10 * time.Minute

func argoPersistenceContext(
	ctx context.Context,
) (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
}

func argoWriteContext(
	ctx context.Context,
) (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.WithoutCancel(ctx), argoRequestTimeout)
}

// Each poll performs at most one submission. The queue worker resumes
// observation after disconnects and restarts without replaying a submission.
func (r *DeploymentRunner) runArgoSync(
	ctx, runCtx context.Context,
	deployment db.Deployment,
	release db.Release,
) {
	if !r.beginLocalWork() {
		return
	}
	defer r.localWork.Done()
	// Cancellation waits for the matching ArgoCD operation to stop. A transport
	// timeout or a disconnected browser does not prove that cluster writes stopped.
	pollCtx, finish := context.WithTimeout(
		context.WithoutCancel(ctx),
		argoRequestTimeout,
	)
	defer finish()
	request, err := r.repo.Queries.GetArgoSyncRequest(pollCtx, deployment.ID)
	if err != nil {
		r.failUnlessCancelled(pollCtx, runCtx, deployment.ID)
		return
	}
	if request.CancelRequested != 0 {
		cancelled, err := r.repo.CancelArgoPackageBeforeSync(
			pollCtx,
			deployment.ID,
		)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return
		}
		if cancelled {
			return
		}
		if request.State == "ready" {
			r.finishArgoSync(
				pollCtx,
				runCtx,
				deployment,
				release,
				"Cancelled",
				"ready",
				"",
			)
			return
		}
	}
	if request.LastCheckedAt+15 > time.Now().Unix() {
		return
	}
	op, err := r.repo.Queries.GetArgoPackageOperation(pollCtx, deployment.ID)
	if err == nil {
		r.pollArgoPackage(pollCtx, runCtx, deployment, release, request, op)
		return
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return
	}
	r.pollArgoSync(pollCtx, ctx, runCtx, deployment, release, request)
}

func (r *DeploymentRunner) pollArgoSync(
	pollCtx, ctx, runCtx context.Context,
	deployment db.Deployment,
	release db.Release,
	request db.ArgocdSyncRequest,
) {
	client, snapshot, err := r.repo.ArgoSyncClient(pollCtx, deployment, request)
	if err != nil {
		if request.State == "ready" {
			r.finishArgoSync(
				pollCtx,
				runCtx,
				deployment,
				release,
				"Failed",
				"ready",
				"",
			)
		}
		if request.State != "ready" {
			r.observeArgoSync(
				pollCtx,
				deployment.ID,
				"uncertain",
				"Unavailable",
				"",
			)
		}
		return
	}
	defer client.Close()
	app, err := client.Get(pollCtx, false)
	if err != nil {
		if request.State == "ready" && argocd.ConfirmedAuthDenial(err) {
			r.argoLog(pollCtx, deployment.ID, argoPrerequisiteMessage(err))
			r.finishArgoSync(
				pollCtx,
				runCtx,
				deployment,
				release,
				"Failed",
				"ready",
				"",
			)
			return
		}
		state := request.State
		if state != "ready" {
			state = "uncertain"
		}
		expected := ""
		if state == "ready" {
			expected = "ready"
		}
		r.observeArgoSync(
			pollCtx,
			deployment.ID,
			state,
			"Unavailable",
			expected,
		)
		return
	}
	if request.State == "ready" {
		var submitted bool
		app, submitted = r.submitArgoSync(
			pollCtx,
			ctx,
			runCtx,
			request,
			client,
			snapshot,
			app,
			func(phase, expectedState string) {
				r.finishArgoSync(
					pollCtx,
					runCtx,
					deployment,
					release,
					phase,
					expectedState,
					"",
				)
			},
		)
		if !submitted {
			return
		}
	}
	r.observeArgoApplication(
		pollCtx,
		runCtx,
		deployment,
		release,
		request,
		snapshot,
		app,
	)
}

func (r *DeploymentRunner) submitArgoSync(
	ctx, shutdownCtx, runCtx context.Context,
	request db.ArgocdSyncRequest,
	client *argocd.Client,
	snapshot argocd.Snapshot,
	app argocd.Application,
	finish func(phase, expectedState string),
) (argocd.Application, bool) {
	if runCtx.Err() != nil || shutdownCtx.Err() != nil || ctx.Err() != nil {
		return app, false
	}
	if _, err := client.CheckApplicationPermissions(ctx, "get", "sync"); err != nil {
		r.argoLog(ctx, request.DeploymentID, argoPrerequisiteMessage(err))
		finish("Failed", "ready")
		return app, false
	}
	if err := app.CheckSnapshot(snapshot); err != nil {
		r.argoLog(
			ctx,
			request.DeploymentID,
			"Sync blocked: the linked Application, destination, source, or policy changed.",
		)
		finish("Failed", "ready")
		return app, false
	}
	r.mu.Lock()
	if r.admissionClosed.Load() || r.stopping || runCtx.Err() != nil ||
		shutdownCtx.Err() != nil || ctx.Err() != nil {
		r.mu.Unlock()
		return app, false
	}
	claimCtx, closeClaim := context.WithTimeout(shutdownCtx, 5*time.Second)
	claimed, err := r.repo.ClaimArgoSyncSubmission(
		claimCtx,
		request.DeploymentID,
	)
	closeClaim()
	r.mu.Unlock()
	if errors.Is(err, argocd.ErrChanged) {
		finish("Failed", "ready")
		return app, false
	}
	if err != nil || !claimed {
		return app, false
	}
	r.argoLog(
		ctx,
		request.DeploymentID,
		"Requesting the approved source revision through ArgoCD. DurpDeploy release scripts will not run.",
	)
	writeCtx, closeWrite := argoWriteContext(ctx)
	app, err = client.Submit(
		writeCtx,
		app,
		snapshot,
		request.OperationKey,
		false,
	)
	closeWrite()
	if err == nil {
		return app, true
	}
	if argocd.IsRejected(err) {
		r.argoLog(
			ctx,
			request.DeploymentID,
			"ArgoCD rejected the sync request. Check Application policy and scoped permissions.",
		)
		finish("Failed", "")
	} else {
		r.observeArgoSync(ctx, request.DeploymentID, "uncertain", "Unconfirmed", "")
		r.argoLog(ctx, request.DeploymentID, "ArgoCD submission is unconfirmed. The queue stays blocked. This request will not be submitted again.")
	}
	return app, false
}

func (r *DeploymentRunner) observeArgoApplication(
	pollCtx, runCtx context.Context,
	deployment db.Deployment,
	release db.Release,
	request db.ArgocdSyncRequest,
	snapshot argocd.Snapshot,
	app argocd.Application,
) {
	if app.UID != snapshot.UID || app.Name != snapshot.Name ||
		app.Namespace != snapshot.Namespace ||
		app.Project != snapshot.Project {
		r.observeArgoSync(pollCtx, deployment.ID, "uncertain", "Changed", "")
		return
	}
	if app.Operation == request.OperationKey {
		switch app.Phase {
		case "Succeeded", "Failed", "Error":
			phase := app.Phase
			failure := ""
			if app.Identity != snapshot.Identity ||
				app.Fingerprint != snapshot.Fingerprint ||
				!slices.Equal(app.OperationRevisions, snapshot.Revisions) {
				phase = "Failed"
				failure = "ArgoCD's operation result did not match the approved Application, destination, or source revision."
			} else if phase != "Succeeded" {
				failure = argoSyncFailure(app)
			} else if request.CancelRequested == 0 {
				now := time.Now()
				failure = argoHealthPending(app, snapshot, now)
				if failure != "" {
					if app.OperationFinishedAt.IsZero() ||
						now.Sub(app.OperationFinishedAt) < argoHealthTimeout {
						r.argoPackageWait(
							pollCtx,
							request,
							"observing",
							"Waiting for health",
							"ArgoCD finished applying changes. Waiting for ArgoCD to report healthy status for the approved revision.",
						)
						return
					}
					phase = "Failed"
				}
			}
			r.finishArgoSync(
				pollCtx,
				runCtx,
				deployment,
				release,
				phase,
				"",
				failure,
			)
			return
		}
	}
	state, phase := "observing", "Running"
	if app.ActiveOperation != request.OperationKey {
		state, phase = "uncertain", "Unconfirmed"
	}
	r.observeArgoSync(pollCtx, deployment.ID, state, phase, "")
}

func argoHealthPending(
	app argocd.Application,
	snapshot argocd.Snapshot,
	now time.Time,
) string {
	switch {
	case app.ActiveOperation != "":
		return "ArgoCD had another active operation before health could be confirmed for the approved revision."
	case !app.HasCurrentComparison() ||
		!slices.Equal(app.Revisions, snapshot.Revisions):
		return "ArgoCD did not report current status for the approved revision before the health timeout."
	case !app.OperationFinishedAt.IsZero() &&
		app.ReconciledAt.Before(app.OperationFinishedAt):
		return "ArgoCD did not reconcile the Application after the sync operation finished before the health timeout."
	case now.Sub(app.ReconciledAt) > 5*time.Minute ||
		now.Sub(app.ReconciledAt) < -time.Minute:
		return "ArgoCD observations remained stale before the health timeout."
	case app.Sync != "Synced" && !app.PruneOnlyOutOfSync:
		return fmt.Sprintf(
			"ArgoCD reported %s sync status for the approved revision before the health timeout.",
			app.Sync,
		)
	case app.Health != "Healthy":
		return fmt.Sprintf(
			"ArgoCD reported %s health instead of Healthy before the health timeout.",
			app.Health,
		)
	default:
		return ""
	}
}

func argoSyncFailure(app argocd.Application) string {
	if app.FailedSyncNamespace {
		return fmt.Sprintf(
			"ArgoCD could not apply workload namespace %q. Check namespace permissions in the AppProject and destination cluster.",
			app.Destination.Namespace,
		)
	}
	if app.MissingSyncNamespace {
		return fmt.Sprintf(
			"ArgoCD could not apply workloads. Namespace %q does not exist on the destination cluster. Check namespace creation settings and permissions in ArgoCD.",
			app.Destination.Namespace,
		)
	}
	if app.FailedSyncResources > 0 {
		return fmt.Sprintf(
			"ArgoCD reported %d resource sync failures in namespace %q. Check the Application's sync result for details.",
			app.FailedSyncResources,
			app.Destination.Namespace,
		)
	}
	return "ArgoCD reported a synchronization failure. Check the Application's sync result for details."
}

func (r *DeploymentRunner) observeArgoSync(
	ctx context.Context,
	id int64,
	state, phase, expectedState string,
) bool {
	ctx, finish := argoPersistenceContext(ctx)
	defer finish()
	changed, err := r.repo.Queries.UpdateArgoSyncObservation(
		ctx,
		db.UpdateArgoSyncObservationParams{
			ExpectedState: expectedState,
			DeploymentID:  id, State: state, Phase: phase, LastCheckedAt: time.Now().Unix(),
		},
	)
	if err != nil {
		slog.Error("persist ArgoCD observation", "deployment_id", id)
		return false
	}
	return changed == 1
}

func (r *DeploymentRunner) argoLog(
	ctx context.Context,
	id int64,
	message string,
) {
	ctx, finish := argoPersistenceContext(ctx)
	defer finish()
	writer := &broadcastWriter{repo: r.repo, broker: r.broker, deploymentID: id,
		stepName: "ArgoCD synchronization", ctx: ctx, scrubber: r.repo.NewScrubber(nil)}
	_, _ = fmt.Fprintln(writer, message)
	writer.Flush()
}

func (r *DeploymentRunner) finishArgoSync(
	ctx, runCtx context.Context,
	deployment db.Deployment,
	release db.Release,
	phase, expectedState, failure string,
) {
	if !r.observeArgoSync(
		ctx,
		deployment.ID,
		"finished",
		phase,
		expectedState,
	) {
		return
	}
	persistCtx, finish := argoPersistenceContext(ctx)
	defer finish()
	request, err := r.repo.Queries.GetArgoSyncRequest(persistCtx, deployment.ID)
	if err != nil {
		r.failArgoSync(persistCtx, runCtx, deployment, release)
		return
	}
	if request.CancelRequested != 0 || phase == "Cancelled" {
		message := "Cancellation confirmed after ArgoCD finished the matching operation. Applied changes remain in the cluster."
		if phase == "Cancelled" {
			message = "Deployment cancelled before synchronization. Completed Application setup remains in ArgoCD."
		}
		r.argoLog(ctx, deployment.ID, message)
		r.finalizeCancellation(persistCtx, runCtx, deployment.ID)
		return
	}
	if phase != "Succeeded" {
		if failure != "" {
			r.argoLog(ctx, deployment.ID, failure)
		}
		r.failArgoSync(persistCtx, runCtx, deployment, release)
		return
	}
	r.verifyArgoSync(context.WithoutCancel(ctx), runCtx, deployment, release)
}

func (r *DeploymentRunner) failArgoSync(
	ctx, runCtx context.Context,
	deployment db.Deployment,
	release db.Release,
) {
	// Cancellation uses the stored request flag. Runner teardown cancels runCtx.
	r.failStep(ctx, runCtx, events.Event{
		Type: events.DeploymentFailed, DeploymentID: deployment.ID,
		ProjectID: release.ProjectID, EnvironmentID: deployment.EnvironmentID,
		Message: "Deployment failed",
	}, false)
}

func (r *DeploymentRunner) verifyArgoSync(
	ctx, runCtx context.Context,
	deployment db.Deployment,
	release db.Release,
) {
	variables, err := r.repo.ListDeploymentVariables(ctx, deployment.ID)
	if err != nil {
		r.failArgoSync(ctx, runCtx, deployment, release)
		return
	}
	resolved, err := ResolveDeploymentVariables(variables, deployment)
	if err != nil {
		r.failArgoSync(ctx, runCtx, deployment, release)
		return
	}
	environment, secretValues := map[string]string{}, []string{}
	for _, variable := range resolved {
		environment[variable.Name] = variable.Value
		if variable.Secret && variable.Value != "" {
			secretValues = append(secretValues, variable.Value)
		}
	}
	stage := artifactStage{}
	check, checkErr := r.repo.Queries.GetDeploymentVerification(
		ctx,
		deployment.ID,
	)
	if checkErr == nil && check.Type == string(verification.Bash) {
		stage, err = r.stageDeployment(runCtx, deployment.ID, environment)
		if err != nil {
			r.failArgoSync(ctx, runCtx, deployment, release)
			return
		}
	}
	if err := r.verifyDeployment(ctx, runCtx, deployment.ID, environment, secretValues, stage); err != nil {
		if errors.Is(err, errContainerCleanup) {
			r.persistCompletion(
				ctx,
				runCtx,
				deployment.ID,
				"cleanup_unconfirmed",
				false,
			)
		} else {
			r.failArgoSync(ctx, runCtx, deployment, release)
		}
		return
	}
	status, persisted := r.persistCompletion(
		ctx,
		runCtx,
		deployment.ID,
		"succeeded",
		false,
	)
	if persisted && status == "succeeded" {
		r.argoLog(
			ctx,
			deployment.ID,
			"ArgoCD synchronization succeeded.",
		)
		r.publish(
			ctx,
			events.Event{
				Type:          events.DeploymentSucceeded,
				DeploymentID:  deployment.ID,
				ProjectID:     release.ProjectID,
				EnvironmentID: deployment.EnvironmentID,
				Message:       "ArgoCD synchronization succeeded",
			},
		)
	}
}

func (r *DeploymentRunner) resumeArgoSync(ctx context.Context, id int64) bool {
	deployment, err := r.repo.Queries.GetDeployment(ctx, id)
	if err != nil || deployment.Operation != repository.ArgoSyncOperation ||
		deployment.Status != "running" {
		return false
	}
	request, err := r.repo.Queries.GetArgoSyncRequest(ctx, id)
	return err == nil && request.State != "finished"
}
