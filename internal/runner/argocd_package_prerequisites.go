package runner

import (
	"context"
	"errors"

	"durpdeploy/internal/argocd"
)

func (w *argoPackageRun) checkPackagePrerequisites(
	ctx, runCtx context.Context,
) bool {
	definition := w.definition
	if w.op.Phase == "project_ready" {
		if update := definition.AppProjectUpdate; update != nil &&
			update.Server == "" {
			w.fail(
				ctx,
				runCtx,
				"Prepare a new deployment to review the exact AppProject update permissions.",
			)
			return false
		}
	} else {
		definition.AppProjectReadRequired = definition.RequiresAppProjectRead()
		definition.AppProject = nil
		definition.AppProjectUpdate = nil
	}
	if _, err := w.client.CheckPackageTarget(ctx, definition.Destination); err != nil {
		w.fail(ctx, runCtx, argoPrerequisiteMessage(err))
		return false
	}
	current, err := w.client.ReadManaged(ctx)
	if err != nil && !errors.Is(err, argocd.ErrMissing) {
		w.fail(ctx, runCtx, argoPrerequisiteMessage(err))
		return false
	}
	_, err = w.client.CheckPackagePermissions(
		ctx,
		definition,
		current,
		"dd-"+w.bundle.SourceKey,
	)
	if err != nil {
		w.fail(ctx, runCtx, argoPrerequisiteMessage(err))
		return false
	}
	return true
}

func argoPrerequisiteMessage(err error) string {
	var permission *argocd.PermissionError
	var field *argocd.FieldError
	switch {
	case errors.Is(err, context.DeadlineExceeded):
		return "ArgoCD did not respond before the deployment prerequisite deadline. Prepare a new deployment."
	case errors.As(err, &permission):
		return permission.Error()
	case errors.As(err, &field):
		return field.Message
	case argocd.ConfirmedAuthDenial(err):
		return "ArgoCD rejected the credential before synchronization. Verify the token and its scoped permissions."
	case errors.Is(err, argocd.ErrHelmIndex),
		errors.Is(err, argocd.ErrCertificate),
		errors.Is(err, argocd.ErrClusterNotReadable),
		errors.Is(err, argocd.ErrPermissionUnverified):
		return err.Error()
	case errors.Is(err, argocd.ErrChanged):
		return "ArgoCD configuration changed after deployment review. Prepare a new deployment."
	default:
		return "Cannot verify ArgoCD deployment prerequisites. Check the connection and prepare a new deployment."
	}
}

func argoTerminalPreflightError(ctx context.Context, err error) bool {
	return err != nil && (argocd.ConfirmedAuthDenial(err) ||
		errors.Is(ctx.Err(), context.DeadlineExceeded) ||
		errors.Is(err, context.DeadlineExceeded))
}
