package runner

import (
	"context"
	"errors"

	"durpdeploy/internal/argocd"
)

func (w *argoPackageRun) projectReady(ctx, runCtx context.Context) {
	if !w.checkPackagePrerequisites(ctx, runCtx) {
		return
	}
	_, err := w.client.ConfirmAppProject(
		ctx,
		w.definition,
		w.request.OperationKey,
	)
	switch {
	case err == nil || errors.Is(err, argocd.ErrChanged):
		w.fail(
			ctx,
			runCtx,
			"The AppProject changed after package review. Prepare a new deployment.",
		)
		return
	case !errors.Is(err, argocd.ErrMissing):
		w.fail(
			ctx,
			runCtx,
			"Cannot read the planned AppProject. Check ArgoCD project permissions.",
		)
		return
	}
	if err := w.client.CheckAppProjectSetup(ctx, w.definition); err != nil {
		w.fail(
			ctx,
			runCtx,
			appProjectCheckMessage(
				err,
				"Cannot verify the ArgoCD installation namespace or destination cluster. Prepare a new deployment.",
			),
		)
		return
	}
	if !w.checkAppProjectWriteApplication(ctx, runCtx) {
		return
	}
	claimed, err := w.claimPhase(ctx, "project_writing")
	if err != nil || !claimed {
		return
	}
	writeCtx, closeWrite := argoSetupWriteContext(ctx, runCtx)
	uid, err := w.client.CreateAppProject(
		writeCtx,
		w.definition,
		w.request.OperationKey,
	)
	closeWrite()
	switch {
	case err == nil:
		w.confirmAppProject(ctx, uid)
	case argocd.IsRejected(err), errors.Is(err, argocd.ErrInvalid),
		errors.Is(err, argocd.ErrChanged):
		w.runner.argoLog(
			ctx,
			w.deployment.ID,
			"ArgoCD rejected AppProject creation. Check projects create permission, or select an existing AppProject that allows this target.",
		)
		w.finish(ctx, runCtx, "Failed")
	default:
		w.waitForAppProject(ctx)
	}
}

func (w *argoPackageRun) checkCreatedAppProject(
	ctx, runCtx context.Context,
) bool {
	if w.definition.AppProject == nil && w.definition.AppProjectUpdate == nil {
		return true
	}
	if _, err := w.confirmReviewedAppProject(ctx); err == nil {
		return true
	}
	w.fail(
		ctx,
		runCtx,
		"Cannot confirm the AppProject from package review. Prepare a new deployment.",
	)
	return false
}

func (w *argoPackageRun) projectWriting(ctx context.Context) {
	if _, err := w.confirmReviewedAppProject(ctx); err == nil {
		// Read-back can recover a lost create response for deployment.
		// Only the accepted create response attests ownership for updates.
		w.confirmAppProject(ctx, "")
		return
	}
	w.waitForAppProject(ctx)
}

func (w *argoPackageRun) confirmAppProject(ctx context.Context, uid string) {
	if w.definition.AppProject != nil {
		persistCtx, finish := argoPersistenceContext(ctx)
		defer finish()
		w.acknowledged(w.runner.repo.ConfirmArgoAppProjectCreation(
			persistCtx, w.deployment.ID, uid,
		))
		return
	}
	w.acknowledged(w.confirmPhase(
		ctx, "application_writing", "repository_ready",
	))
}

func (w *argoPackageRun) waitForAppProject(ctx context.Context) {
	if w.definition.AppProjectUpdate != nil {
		w.runner.argoPackageWait(
			ctx,
			w.request,
			"uncertain",
			"AppProject update unconfirmed",
			"DurpDeploy will check the AppProject without repeating the update.",
		)
		return
	}
	w.runner.argoPackageWait(
		ctx, w.request, "uncertain", "AppProject creation unconfirmed",
		"DurpDeploy will check the AppProject without repeating creation.",
	)
}

func (w *argoPackageRun) confirmReviewedAppProject(
	ctx context.Context,
) (string, error) {
	if w.definition.AppProjectUpdate != nil {
		return "", w.client.ConfirmAppProjectUpdate(
			ctx,
			w.definition,
			w.request.OperationKey,
		)
	}
	return w.client.ConfirmAppProject(ctx, w.definition, w.request.OperationKey)
}

func (w *argoPackageRun) updateAppProject(
	ctx, setupCtx, runCtx context.Context,
) {
	if !w.checkPackagePrerequisites(setupCtx, runCtx) {
		return
	}
	next, err := w.client.PrepareAppProjectUpdate(
		setupCtx, w.definition, w.request.OperationKey,
	)
	if err != nil {
		w.fail(
			setupCtx,
			runCtx,
			appProjectCheckMessage(
				err,
				"Cannot verify the AppProject policy from deployment review. Prepare a new deployment.",
			),
		)
		return
	}
	if !w.checkAppProjectWriteApplication(setupCtx, runCtx) {
		return
	}
	claimCtx, closeClaim := w.runner.admissionContext(ctx)
	if claimCtx.Err() != nil {
		closeClaim()
		return
	}
	claimed, err := w.runner.repo.ClaimArgoAppProjectUpdate(
		claimCtx,
		w.deployment.ID,
	)
	closeClaim()
	if err != nil || !claimed {
		return
	}
	// Keep the write independent of cancellation once its intent is recorded.
	writeCtx, closeWrite := argoWriteContext(ctx)
	err = w.client.UpdateManagedAppProject(writeCtx, next)
	closeWrite()
	var message string
	switch {
	case err == nil:
		w.confirmAppProject(ctx, "")
		return
	case errors.Is(err, argocd.ErrChanged), errors.Is(err, argocd.ErrMissing):
		message = "The AppProject changed after package review. Prepare a new deployment."
	case argocd.IsRejected(err), errors.Is(err, argocd.ErrInvalid):
		message = "ArgoCD rejected the AppProject update. Check the token's project, cluster, and repository permissions."
	default:
		w.waitForAppProject(ctx)
		return
	}
	if w.confirmPhase(ctx, "application_writing", "stopped") == nil {
		w.runner.argoLog(ctx, w.deployment.ID, message)
		w.finish(ctx, runCtx, "Failed")
	}
}

func appProjectCheckMessage(err error, fallback string) string {
	var field *argocd.FieldError
	if errors.As(err, &field) {
		return field.Message
	}
	return fallback
}

func (w *argoPackageRun) checkAppProjectWriteApplication(
	ctx, runCtx context.Context,
) bool {
	current, err := w.client.ReadManaged(ctx)
	if w.before.UID == "" && errors.Is(err, argocd.ErrMissing) {
		return true
	}
	if w.before.UID != "" && err == nil && current.Checkpoint == w.before &&
		w.existingPackageProblem(ctx, current) == "" {
		return true
	}
	w.fail(
		ctx,
		runCtx,
		"Cannot confirm the Application from package review. Check its identity and scoped permissions, then prepare a new deployment.",
	)
	return false
}
