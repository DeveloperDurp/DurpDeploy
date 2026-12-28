package api

// Weekly deployment windows use server local time.
// swagger:model DeploymentWindowPolicy
//
//nolint:unused // Used by Swagger specification generation.
type swaggerDeploymentWindowPolicy struct {
	// Only project overrides can inherit. Custom windows replace the default.
	// enum: inherit,unrestricted,custom
	// required: true
	Mode string `json:"mode"`
	// Supply at least one window for custom mode. Otherwise leave this empty.
	// max items: 128
	Windows []swaggerDeploymentWindow `json:"windows"`
}

// swagger:model DeploymentWindow
//
//nolint:unused // Used by Swagger specification generation.
type swaggerDeploymentWindow struct {
	// Select starting weekdays. Sunday is 0 and Saturday is 6.
	// required: true
	// min items: 1
	// max items: 7
	// unique: true
	Days []int `json:"days"`
	// Inclusive HH:MM start.
	// required: true
	Start string `json:"start"`
	// Exclusive HH:MM end. Earlier times end the next day.
	// required: true
	End string `json:"end"`
}

// swagger:parameters setEnvironmentWindows setProjectWindows
//
//nolint:unused // Used by Swagger specification generation.
type deploymentWindowBody struct {
	// in: body
	// required: true
	Body swaggerDeploymentWindowPolicy `json:"body"`
}

// swagger:parameters getProjectWindows setProjectWindows deleteProjectWindows
//
//nolint:unused // Used by Swagger specification generation.
type deploymentWindowEnvID struct {
	// in: path
	// required: true
	EnvironmentID int64 `json:"envId"`
}

// swagger:route GET /environments/{id}/deployment-windows deployments getEnvironmentWindows
//
// Get default deployment windows.
//
//	Security:
//	  bearer:
//
//	Responses:
//	  200: body:DeploymentWindowPolicy
//	  400: body:BadRequestError
//	  401: body:UnauthorizedError
//	  403: body:ForbiddenError
//	  404: body:NotFoundError
//	  500: body:ServerError

// swagger:route PUT /environments/{id}/deployment-windows deployments setEnvironmentWindows
//
// Replace default deployment windows as a global administrator.
//
//	Security:
//	  bearer:
//
//	Responses:
//	  200: body:DeploymentWindowPolicy
//	  400: body:BadRequestError
//	  401: body:UnauthorizedError
//	  403: body:ForbiddenError
//	  404: body:NotFoundError
//	  413: body:RequestEntityTooLargeError
//	  415: body:ErrorResponse
//	  422: body:ValidationError
//	  500: body:ServerError

// swagger:route DELETE /environments/{id}/deployment-windows deployments deleteEnvironmentWindows
//
// Remove default windows as a global administrator.
//
//	Security:
//	  bearer:
//
//	Responses:
//	  204: body:EmptyResponse
//	  400: body:BadRequestError
//	  401: body:UnauthorizedError
//	  403: body:ForbiddenError
//	  404: body:NotFoundError
//	  413: body:RequestEntityTooLargeError
//	  500: body:ServerError

// swagger:route GET /projects/{id}/environments/{envId}/deployment-windows deployments getProjectWindows
//
// Get the project override or inherit mode.
//
//	Security:
//	  bearer:
//
//	Responses:
//	  200: body:DeploymentWindowPolicy
//	  400: body:BadRequestError
//	  401: body:UnauthorizedError
//	  403: body:ForbiddenError
//	  404: body:NotFoundError
//	  500: body:ServerError

// swagger:route PUT /projects/{id}/environments/{envId}/deployment-windows deployments setProjectWindows
//
// Replace the project override with Maintainer permission.
//
//	Security:
//	  bearer:
//
//	Responses:
//	  200: body:DeploymentWindowPolicy
//	  400: body:BadRequestError
//	  401: body:UnauthorizedError
//	  403: body:ForbiddenError
//	  404: body:NotFoundError
//	  413: body:RequestEntityTooLargeError
//	  415: body:ErrorResponse
//	  422: body:ValidationError
//	  500: body:ServerError

// swagger:route DELETE /projects/{id}/environments/{envId}/deployment-windows deployments deleteProjectWindows
//
// Restore inheritance with Maintainer permission.
//
//	Security:
//	  bearer:
//
//	Responses:
//	  204: body:EmptyResponse
//	  400: body:BadRequestError
//	  401: body:UnauthorizedError
//	  403: body:ForbiddenError
//	  404: body:NotFoundError
//	  413: body:RequestEntityTooLargeError
//	  500: body:ServerError

// swagger:route POST /deployments/{id}/run-now deployments runDeploymentNow
//
// Bypass the window for one held deployment as a global administrator.
//
//	Security:
//	  bearer:
//
//	Responses:
//	  204: body:EmptyResponse
//	  400: body:BadRequestError
//	  401: body:UnauthorizedError
//	  403: body:ForbiddenError
//	  404: body:NotFoundError
//	  409: body:ConflictError
//	  413: body:RequestEntityTooLargeError
//	  500: body:ServerError
