package runner

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"

	"durpdeploy/internal/argocd"
	"durpdeploy/internal/db"
	"durpdeploy/internal/repository"
)

type argoPackageRun struct {
	runner     *DeploymentRunner
	deployment db.Deployment
	release    db.Release
	request    db.ArgocdSyncRequest
	op         db.ArgocdPackageOperation
	bundle     db.ArgocdPackageBundle
	client     *argocd.Client
	definition argocd.ManagedDefinition
	before     argocd.ManagedCheckpoint
}

func (w *argoPackageRun) finish(ctx, runCtx context.Context, phase string) {
	w.runner.finishArgoSync(ctx, runCtx, w.deployment, w.release, phase, "", "")
}

func (w *argoPackageRun) fail(ctx, runCtx context.Context, message string) {
	if runCtx.Err() != nil {
		return
	}
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		message = argoPrerequisiteMessage(ctx.Err())
	}
	persistCtx, finish := argoPersistenceContext(ctx)
	claimed, err := w.runner.repo.StopArgoPackagePhase(
		persistCtx,
		w.deployment.ID,
		w.op.Phase,
	)
	finish()
	if err == nil && claimed {
		w.runner.argoLog(ctx, w.deployment.ID, message)
		w.finish(ctx, runCtx, "Failed")
	}
}

func (w *argoPackageRun) claimPhase(
	ctx context.Context,
	next string,
) (bool, error) {
	persistCtx, finish := w.runner.admissionContext(ctx)
	defer finish()
	if persistCtx.Err() != nil {
		return false, nil
	}
	return w.runner.repo.ClaimArgoPackagePhase(
		persistCtx, w.deployment.ID, w.op.Phase, next,
	)
}

func (w *argoPackageRun) confirmPhase(
	ctx context.Context,
	expected, next string,
) error {
	persistCtx, finish := argoPersistenceContext(ctx)
	defer finish()
	return w.runner.repo.ConfirmArgoPackagePhase(
		persistCtx, w.deployment.ID, expected, next,
	)
}

func (w *argoPackageRun) confirmApplication(
	ctx context.Context,
	app argocd.ManagedApplication,
) error {
	persistCtx, finish := argoPersistenceContext(ctx)
	defer finish()
	return w.runner.repo.ConfirmArgoPackageApplication(
		persistCtx,
		w.deployment.ID,
		app,
	)
}

func (w *argoPackageRun) acknowledged(err error) {
	// Durable intent remains available for read-back recovery after a storage failure.
	if err != nil && !errors.Is(err, argocd.ErrChanged) {
		slog.Error(
			"persist ArgoCD package acknowledgement",
			"deployment_id",
			w.deployment.ID,
		)
	}
}

func (r *DeploymentRunner) argoPackageWait(
	ctx context.Context,
	request db.ArgocdSyncRequest,
	state, phase, message string,
) {
	if r.observeArgoSync(ctx, request.DeploymentID, state, phase, "") &&
		request.Phase != phase {
		r.argoLog(ctx, request.DeploymentID, message)
	}
}

func (r *DeploymentRunner) pollArgoPackage(
	ctx, runCtx context.Context,
	deployment db.Deployment,
	release db.Release,
	request db.ArgocdSyncRequest,
	op db.ArgocdPackageOperation,
) {
	w := argoPackageRun{
		runner:     r,
		deployment: deployment,
		release:    release,
		request:    request,
		op:         op,
	}
	if op.Phase == "cancelled" {
		w.finish(ctx, runCtx, "Cancelled")
		return
	}
	if op.Phase == "stopped" {
		w.finish(ctx, runCtx, "Failed")
		return
	}
	bundle, err := r.repo.Queries.GetArgoPackageBundle(ctx, op.BundleID)
	if err != nil {
		return
	}
	w.bundle = bundle
	client, err := r.repo.ArgoPackageClient(ctx, request, bundle)
	if err != nil {
		w.fail(
			ctx,
			runCtx,
			"Cannot read the retained ArgoCD credentials. No new write was sent.",
		)
		return
	}
	defer client.Close()
	w.client = client
	if json.Unmarshal([]byte(bundle.DefinitionJson), &w.definition) != nil ||
		json.Unmarshal([]byte(bundle.BeforeJson), &w.before) != nil {
		w.fail(ctx, runCtx, "The retained package plan is invalid.")
		return
	}
	setupCtx, stopSetup := argoSetupContext(ctx, runCtx)
	defer stopSetup()
	switch op.Phase {
	case "ready":
		w.ready(setupCtx, runCtx)
	case "project_ready":
		if w.definition.AppProjectUpdate != nil {
			w.updateAppProject(ctx, setupCtx, runCtx)
		} else {
			w.projectReady(setupCtx, runCtx)
		}
	case "repository_ready":
		w.repositoryReady(setupCtx, runCtx)
	case "project_writing":
		w.projectWriting(ctx)
	case "repository_writing":
		w.repositoryWriting(ctx)
	case "application_ready":
		w.applicationReady(ctx, setupCtx, runCtx)
	case "application_writing":
		if op.WriteUid == repository.ArgoPackageProjectUpdateIntent {
			w.projectWriting(ctx)
		} else {
			w.applicationWriting(ctx)
		}
	case "configured":
		w.configured(setupCtx, runCtx)
	case "sync_writing", "observing":
		w.observing(ctx, runCtx)
	}
}

func argoSetupContext(ctx, runCtx context.Context) (context.Context, func()) {
	setupCtx, cancel := context.WithCancel(ctx)
	detach := context.AfterFunc(runCtx, cancel)
	return setupCtx, func() {
		detach()
		cancel()
	}
}

func argoSetupWriteContext(
	ctx, runCtx context.Context,
) (context.Context, func()) {
	writeCtx, closeWrite := argoWriteContext(ctx)
	setupCtx, stopSetup := argoSetupContext(writeCtx, runCtx)
	return setupCtx, func() {
		stopSetup()
		closeWrite()
	}
}

func (w *argoPackageRun) ready(ctx, runCtx context.Context) {
	if w.definition.ReplacesUID != "" && w.before.UID == "" {
		if _, err := w.client.ReadManaged(ctx); !errors.Is(
			err,
			argocd.ErrMissing,
		) {
			w.fail(
				ctx,
				runCtx,
				"Cannot confirm the Application is still missing. Prepare a new deployment and check ArgoCD access.",
			)
			return
		}
	}
	next := "repository_ready"
	if w.definition.AppProject != nil || w.definition.AppProjectUpdate != nil {
		next = "project_ready"
	}
	claimed, err := w.claimPhase(ctx, next)
	if errors.Is(err, argocd.ErrChanged) {
		w.fail(
			ctx,
			runCtx,
			"The package configuration changed after approval. Prepare a new deployment.",
		)
	}
	if err == nil && claimed {
		w.runner.argoLog(
			ctx,
			w.deployment.ID,
			"Approved package deployment started. Release scripts will not run.",
		)
	}
}

func (w *argoPackageRun) repositoryReady(ctx, runCtx context.Context) {
	if !w.checkCreatedAppProject(ctx, runCtx) {
		return
	}
	if !w.checkPackageNamespaceScope(ctx, runCtx) {
		return
	}
	if !w.checkPackagePrerequisites(ctx, runCtx) {
		return
	}
	persistCtx, finish := w.runner.admissionContext(ctx)
	if persistCtx.Err() != nil {
		finish()
		return
	}
	if err := w.runner.repo.PublishArgoPackage(persistCtx, w.deployment.ID, w.bundle); err != nil {
		finish()
		if w.runner.admissionClosed.Load() {
			return
		}
		w.fail(ctx, runCtx, "Cannot publish the approved package source.")
		return
	}
	source, err := w.runner.repo.Queries.GetArgoPackageSourceByKey(
		persistCtx,
		w.bundle.SourceKey,
	)
	finish()
	if err != nil {
		return
	}
	err = w.client.ReadManagedRepository(
		ctx,
		source.SourceUrl,
		"dd-"+source.SourceKey,
	)
	if err == nil {
		w.acknowledged(w.confirmPhase(ctx, w.op.Phase, "application_ready"))
		return
	}
	if !errors.Is(err, argocd.ErrMissing) {
		w.fail(
			ctx,
			runCtx,
			"Cannot verify the ArgoCD repository. Check scoped repository permissions and source ownership.",
		)
		return
	}
	if _, err := w.client.CheckRepositoryCreatePermission(ctx, source.SourceUrl); err != nil {
		w.fail(ctx, runCtx, argoPrerequisiteMessage(err))
		return
	}
	password, err := w.runner.repo.ArgoSourcePassword(source)
	if err != nil {
		w.fail(ctx, runCtx, "Cannot read the package source credential.")
		return
	}
	if !w.checkPackageNamespaceScope(ctx, runCtx) {
		return
	}
	claimed, err := w.claimPhase(ctx, "repository_writing")
	if err != nil || !claimed {
		return
	}
	writeCtx, closeWrite := argoSetupWriteContext(ctx, runCtx)
	err = w.client.CreateManagedRepository(
		writeCtx,
		source.SourceUrl,
		"dd-"+source.SourceKey,
		password,
	)
	closeWrite()
	if err == nil {
		w.acknowledged(
			w.confirmPhase(ctx, "repository_writing", "application_ready"),
		)
		return
	}
	if argocd.IsRejected(err) {
		w.runner.argoLog(
			ctx,
			w.deployment.ID,
			"ArgoCD rejected source registration. Check source reachability, TLS trust, and scoped repository permissions.",
		)
		w.finish(ctx, runCtx, "Failed")
		return
	}
	w.runner.argoPackageWait(
		ctx,
		w.request,
		"uncertain",
		"Checking source registration",
		"Source registration is unconfirmed. DurpDeploy will inspect it without repeating the write.",
	)
}

func (w *argoPackageRun) repositoryWriting(ctx context.Context) {
	source, err := w.runner.repo.Queries.GetArgoPackageSourceByKey(
		ctx,
		w.bundle.SourceKey,
	)
	if err != nil {
		return
	}
	if err := w.client.ReadManagedRepository(ctx, source.SourceUrl, "dd-"+source.SourceKey); err == nil {
		w.acknowledged(w.confirmPhase(ctx, w.op.Phase, "application_ready"))
		return
	}
	w.runner.argoPackageWait(
		ctx,
		w.request,
		"uncertain",
		"Source unconfirmed",
		"Source registration is unconfirmed. Check ArgoCD repository access; the queue remains blocked.",
	)
}

func (w *argoPackageRun) applicationReady(
	ctx, setupCtx, runCtx context.Context,
) {
	if !w.checkCreatedAppProject(setupCtx, runCtx) {
		return
	}
	if err := w.client.CheckRegisteredPackagePolicy(
		setupCtx, w.definition, "dd-"+w.bundle.SourceKey,
	); err != nil {
		w.fail(setupCtx, runCtx, argoPrerequisiteMessage(err))
		return
	}
	if err := w.client.CheckManagedRepositoryIndex(setupCtx, w.definition.RepositoryURL); err != nil &&
		!errors.Is(err, argocd.ErrPermissionUnverified) {
		w.fail(setupCtx, runCtx, argoPrerequisiteMessage(err))
		return
	}
	current, readErr := w.client.ReadManaged(setupCtx)
	var existing *argocd.ManagedApplication
	uid := ""
	if readErr == nil {
		if message := w.existingPackageProblem(setupCtx, current); message != "" {
			w.fail(setupCtx, runCtx, message)
			return
		}
		existing = &current
		uid = current.Application.UID
	} else if !errors.Is(readErr, argocd.ErrMissing) || w.before.UID != "" {
		w.fail(setupCtx, runCtx, "Cannot confirm the expected Application. Check identity and scoped permissions.")
		return
	}
	matches := existing != nil && w.client.ManagedMatches(current, w.definition)
	readCtx, closeRead := argoPersistenceContext(ctx)
	defer closeRead()
	if existing != nil && !matches {
		settings, err := w.runner.repo.Queries.GetArgoPackageConfig(
			readCtx,
			db.GetArgoPackageConfigParams{
				ProjectID: w.bundle.ProjectID, EnvironmentID: w.bundle.EnvironmentID,
			},
		)
		if err != nil {
			return
		}
		if settings.ActiveBundleID == "" {
			w.fail(
				ctx,
				runCtx,
				repository.ArgoPackageReconnectMessage,
			)
			return
		}
	}
	operation := w.request.OperationKey
	if existing == nil {
		source, err := w.runner.repo.Queries.GetArgoPackageSourceByKey(
			readCtx,
			w.bundle.SourceKey,
		)
		if err != nil {
			return
		}
		operation = argocd.ManagedCreateOperation(
			operation,
			source.CredentialHash,
		)
	}
	closeRead()
	if !w.checkPackageNamespaceScope(setupCtx, runCtx) {
		return
	}
	if matches && w.definition.ReplacesUID != "" {
		recoverCtx, closeRecover := argoPersistenceContext(ctx)
		err := w.runner.repo.ConfirmArgoPackageRecovery(
			recoverCtx,
			w.deployment.ID,
			current,
		)
		closeRecover()
		if errors.Is(err, argocd.ErrChanged) {
			w.fail(
				ctx,
				runCtx,
				"The recovered Application changed. Prepare a new deployment.",
			)
			return
		}
		w.acknowledged(err)
		return
	}
	claimCtx, closeClaim := w.runner.admissionContext(ctx)
	defer closeClaim()
	if claimCtx.Err() != nil {
		return
	}
	claimed, err := w.runner.repo.ClaimArgoPackageApplicationWrite(
		claimCtx,
		w.deployment.ID,
		uid,
	)
	closeClaim()
	if errors.Is(err, argocd.ErrChanged) {
		w.fail(
			ctx,
			runCtx,
			"The linked Application changed. Prepare a new deployment.",
		)
		return
	}
	if err != nil || !claimed {
		return
	}
	if matches {
		w.acknowledged(w.confirmApplication(ctx, current))
		return
	}
	w.writeApplication(ctx, runCtx, existing, operation)
}

func (w *argoPackageRun) writeApplication(
	ctx, runCtx context.Context,
	existing *argocd.ManagedApplication,
	operation string,
) {
	writeCtx, closeWrite := argoWriteContext(ctx)
	if existing == nil {
		setupCtx, stopSetup := argoSetupContext(writeCtx, runCtx)
		defer stopSetup()
		writeCtx = setupCtx
	}
	written, err := w.client.WriteManaged(
		writeCtx,
		w.definition,
		existing,
		operation,
	)
	closeWrite()
	if existing == nil && runCtx.Err() != nil {
		return
	}
	if err == nil {
		w.acknowledged(w.confirmApplication(ctx, written))
		return
	}
	if argocd.IsRejected(err) {
		if existing == nil &&
			(errors.Is(err, argocd.ErrChanged) || errors.Is(err, argocd.ErrPolicy)) {
			// A cancelled create can become visible between this attempt's read and POST.
			readCtx, closeRead := argoSetupWriteContext(ctx, runCtx)
			current, readErr := w.client.ReadManaged(readCtx)
			closeRead()
			if readErr == nil &&
				w.confirmApplication(ctx, current) == nil {
				return
			}
		}
		if err := w.confirmPhase(ctx, "application_writing", "stopped"); err != nil {
			w.acknowledged(err)
			return
		}
		w.runner.argoLog(
			ctx,
			w.deployment.ID,
			"ArgoCD rejected Application configuration. Check source, namespace, AppProject policy, and create/update permissions.",
		)
		w.finish(ctx, runCtx, "Failed")
		return
	}
	w.runner.argoPackageWait(
		ctx,
		w.request,
		"uncertain",
		"Checking Application write",
		"Application configuration is unconfirmed. DurpDeploy will inspect it without repeating the write.",
	)
}

func (w *argoPackageRun) existingPackageProblem(
	ctx context.Context,
	current argocd.ManagedApplication,
) string {
	if w.definition.ReplacesUID != "" &&
		(w.before.UID == "" || current.Checkpoint != w.before ||
			!w.client.ManagedMatches(current, w.definition)) {
		return "The Application changed after package review. Prepare a new deployment."
	}
	if (w.before.UID != "" && current.Checkpoint.UID != w.before.UID) ||
		current.Owner != w.definition.Owner ||
		current.Application.ActiveOperation != "" {
		return "The Application changed after package review. Prepare a new deployment."
	}
	if current.Checkpoint != w.before {
		// A prior approved queued deployment may have advanced this same owned Application.
		checkpoint, err := w.runner.repo.CurrentArgoPackageCheckpoint(
			ctx,
			w.bundle.ProjectID,
			w.bundle.EnvironmentID,
			w.client,
		)
		if err != nil || checkpoint != current.Checkpoint {
			return "The Application no longer matches the last confirmed managed deployment."
		}
	}
	return ""
}

func (w *argoPackageRun) applicationWriting(ctx context.Context) {
	current, err := w.client.ReadManaged(ctx)
	if err == nil && w.client.ManagedMatches(current, w.definition) &&
		(w.op.WriteUid == "" || w.op.WriteUid == repository.ArgoPackageCreateIntent ||
			w.op.WriteUid == current.Application.UID) {
		w.acknowledged(w.confirmApplication(ctx, current))
		return
	}
	w.runner.argoPackageWait(
		ctx,
		w.request,
		"uncertain",
		"Application unconfirmed",
		"Application configuration is unconfirmed. Check ArgoCD; the queue remains blocked.",
	)
}

func (w *argoPackageRun) configured(ctx, runCtx context.Context) {
	if _, err := w.client.CheckApplicationPermissions(ctx, "get", "sync"); argoTerminalPreflightError(
		ctx,
		err,
	) {
		w.fail(ctx, runCtx, argoPrerequisiteMessage(err))
		return
	}
	if w.definition.NamespaceScope != "" &&
		!w.checkPackageNamespaceScope(ctx, runCtx) {
		return
	}
	current, err := w.client.ReadManaged(ctx)
	if err != nil {
		if argoTerminalPreflightError(ctx, err) {
			w.fail(ctx, runCtx, argoPrerequisiteMessage(err))
			return
		}
		if !w.checkCreatedAppProject(ctx, runCtx) {
			return
		}
		w.runner.argoPackageWait(
			ctx,
			w.request,
			"submitting",
			"Waiting for Application",
			"Waiting for the configured Application to become readable.",
		)
		return
	}
	var expected argocd.Snapshot
	if json.Unmarshal([]byte(w.request.SnapshotJson), &expected) != nil ||
		current.Application.Identity != expected.Identity ||
		!w.client.ManagedMatches(current, w.definition) {
		w.fail(
			ctx,
			runCtx,
			"The configured Application changed before synchronization. Prepare a new deployment.",
		)
		return
	}
	app, err := w.client.Get(ctx, true)
	if err != nil {
		if argoTerminalPreflightError(ctx, err) {
			w.fail(ctx, runCtx, argoPrerequisiteMessage(err))
			return
		}
		if !w.checkCreatedAppProject(ctx, runCtx) {
			return
		}
		w.runner.argoPackageWait(
			ctx,
			w.request,
			"submitting",
			"Waiting for package source",
			"Waiting for ArgoCD to read the package source. Check source URL, TLS, and repository permissions.",
		)
		return
	}
	snapshot, err := app.Snapshot()
	if err != nil {
		w.runner.argoPackageWait(
			ctx,
			w.request,
			"submitting",
			"Waiting for package version",
			"Waiting for ArgoCD to resolve the approved package version. Check the Application source in ArgoCD.",
		)
		return
	}
	if snapshot.Fingerprint != expected.Fingerprint ||
		snapshot.Identity != expected.Identity ||
		len(snapshot.Revisions) != 1 ||
		snapshot.Revisions[0] != w.bundle.ChartVersion {
		w.fail(ctx, runCtx,
			"The approved package source no longer matches the Application.",
		)
		return
	}
	if !w.checkCreatedAppProject(ctx, runCtx) {
		return
	}
	if !w.checkPackageNamespaceScope(ctx, runCtx) {
		return
	}
	claimed, err := w.claimPhase(ctx, "sync_writing")
	if err != nil || !claimed {
		return
	}
	writeCtx, closeWrite := argoWriteContext(ctx)
	submitted, err := w.client.Submit(
		writeCtx,
		app,
		snapshot,
		w.request.OperationKey,
		w.definition.NamespaceServer != "",
	)
	closeWrite()
	if err == nil {
		w.acknowledged(w.confirmPhase(ctx, "sync_writing", "observing"))
		w.runner.observeArgoApplication(
			ctx,
			runCtx,
			w.deployment,
			w.release,
			w.request,
			snapshot,
			submitted,
		)
		return
	}
	if argocd.IsRejected(err) {
		w.runner.argoLog(
			ctx,
			w.deployment.ID,
			"ArgoCD rejected package synchronization. Check sync permissions and Application policy.",
		)
		w.finish(ctx, runCtx, "Failed")
		return
	}
	w.runner.argoPackageWait(
		ctx,
		w.request,
		"uncertain",
		"Checking synchronization",
		"Package synchronization is unconfirmed. It will not be submitted again.",
	)
}

func (w *argoPackageRun) checkPackageNamespaceScope(
	ctx, runCtx context.Context,
) bool {
	err := w.client.CheckNamespaceScope(ctx, w.definition)
	if err == nil {
		return true
	}
	const policyPending = "Waiting for AppProject policy"
	if errors.Is(err, argocd.ErrAppProjectPolicyPending) &&
		w.op.Phase == "repository_ready" && w.request.Phase != policyPending {
		w.runner.argoPackageWait(
			ctx,
			w.request,
			"submitting",
			policyPending,
			"ArgoCD accepted the AppProject update. Waiting for the effective policy.",
		)
		return false
	}
	w.fail(
		ctx,
		runCtx,
		"ArgoCD could not confirm the AppProject's namespace creation policy. Prepare a new deployment.",
	)
	return false
}

func (w *argoPackageRun) observing(ctx, runCtx context.Context) {
	app, err := w.client.Get(ctx, false)
	if err != nil {
		w.runner.argoPackageWait(
			ctx,
			w.request,
			"uncertain",
			"Synchronization unconfirmed",
			"Cannot confirm package synchronization. The queue remains blocked.",
		)
		return
	}
	var snapshot argocd.Snapshot
	if json.Unmarshal([]byte(w.request.SnapshotJson), &snapshot) != nil {
		return
	}
	w.runner.observeArgoApplication(
		ctx,
		runCtx,
		w.deployment,
		w.release,
		w.request,
		snapshot,
		app,
	)

}
