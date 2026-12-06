package handler

import (
	"errors"
	"net/http"

	"durpdeploy/internal/agentexecution"
	"durpdeploy/internal/argocd"
	"durpdeploy/internal/artifact"
	"durpdeploy/internal/containerenv"
	"durpdeploy/internal/repository"
	"durpdeploy/internal/stepdefinition"
	"durpdeploy/internal/verification"
)

func ArtifactErrorStatus(err error) int {
	var missing *repository.PackageMissingError
	if errors.As(err, &missing) {
		return http.StatusUnprocessableEntity
	}
	switch {
	case errors.Is(err, artifact.ErrGateConfig),
		errors.Is(err, repository.ErrAnsibleCheckMode),
		errors.Is(err, stepdefinition.ErrInvalidAnsible),
		errors.Is(err, agentexecution.ErrLimits),
		errors.Is(err, artifact.ErrInvalid),
		errors.Is(err, verification.ErrInvalid),
		errors.Is(err, containerenv.ErrReserved),
		errors.Is(err, repository.ErrVariableName),
		errors.Is(err, argocd.ErrHelmValueMapping),
		errors.Is(err, artifact.ErrChecksum),
		errors.Is(err, repository.ErrArtifactPathReserved):
		return http.StatusUnprocessableEntity
	case errors.Is(err, repository.ErrVariableParent):
		return http.StatusUnprocessableEntity
	case errors.Is(err, repository.ErrDeploymentParent):
		return http.StatusConflict
	case errors.Is(err, repository.ErrArtifactRepositoryPinned):
		return http.StatusConflict
	case errors.Is(err, artifact.ErrFetch):
		return http.StatusBadGateway
	default:
		return 0
	}
}

func writeArtifactError(w http.ResponseWriter, err error) bool {
	status := ArtifactErrorStatus(err)
	if status == 0 {
		return false
	}
	if errors.Is(err, repository.ErrVariableName) ||
		errors.Is(err, argocd.ErrHelmValueMapping) ||
		errors.Is(err, repository.ErrVariableParent) ||
		errors.Is(err, repository.ErrDeploymentParent) {
		SetToastError(w, err.Error())
	}
	http.Error(w, err.Error(), status)
	return true
}
