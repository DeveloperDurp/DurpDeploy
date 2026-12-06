package api

import (
	"durpdeploy/internal/argocd"
	"durpdeploy/internal/repository"
)

// swagger:model ArgoApplications
//
//nolint:unused // Used by Swagger specification generation.
type swaggerArgoApplications []argocd.Application

// swagger:parameters getArgoDashboard getArgoConnection getArgoSyncPlan getArgoPackageApplication
//
//nolint:unused // Used by Swagger specification generation.
type swaggerArgoProjectParams struct {
	// in: path
	// required: true
	ID int64 `json:"id"`
	// in: query
	EnvironmentID int64 `json:"environment_id"`
}

// swagger:parameters listProjectArgoInstances
//
//nolint:unused // Used by Swagger specification generation.
type swaggerArgoInstanceTargetParams struct {
	// in: path
	// required: true
	ID int64 `json:"id"`
}

// swagger:parameters saveArgoConnection
//
//nolint:unused // Used by Swagger specification generation.
type swaggerArgoSaveParams struct {
	// in: path
	// required: true
	ID int64 `json:"id"`
	// in: body
	// required: true
	Body argoConnectionRequest
}

// swagger:parameters saveArgoPackageApplication
//
//nolint:unused // Used by Swagger specification generation.
type swaggerArgoPackageSaveParams struct {
	// in: path
	// required: true
	ID int64 `json:"id"`
	// in: body
	// required: true
	Body repository.ArgoPackageInput
}

// swagger:parameters prepareArgoPackageApplication
//
//nolint:unused // Used by Swagger specification generation.
type swaggerArgoPackagePrepareParams struct {
	// in: path
	// required: true
	ID int64 `json:"id"`
	// in: body
	// required: true
	Body struct {
		ReleaseID     int64 `json:"release_id"`
		EnvironmentID int64 `json:"environment_id"`
	}
}

// swagger:parameters removeArgoConnection
//
//nolint:unused // Used by Swagger specification generation.
type swaggerArgoRemoveParams struct {
	// in: path
	// required: true
	ID int64 `json:"id"`
	// in: query
	// required: true
	Revision int64 `json:"revision"`
	// in: query
	EnvironmentID int64 `json:"environment_id"`
}

// swagger:parameters discoverArgoApplications
//
//nolint:unused // Used by Swagger specification generation.
type swaggerArgoDiscoverParams struct {
	// in: path
	// required: true
	ID int64 `json:"id"`
	// in: query
	EnvironmentID int64 `json:"environment_id"`
	// in: body
	// required: true
	Body argoConnectionRequest
}

// swagger:parameters createArgoSync
//
//nolint:unused // Used by Swagger specification generation.
type swaggerArgoSyncParams struct {
	// in: path
	// required: true
	ID int64 `json:"id"`
	// in: header
	IdempotencyKey string `json:"Idempotency-Key"`
	// in: body
	// required: true
	Body repository.ArgoSyncInput
}

// swagger:parameters getArgoSyncRecord
//
//nolint:unused // Used by Swagger specification generation.
type swaggerArgoRecordParams struct {
	// in: path
	// required: true
	ID int64 `json:"id"`
	// in: path
	// required: true
	SyncID int64 `json:"syncId"`
}
