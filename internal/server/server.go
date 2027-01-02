// allow: SIZE_OK — centralized route registration required by AGENTS.md.
package server

import (
	"durpdeploy/internal/agentexecution"
	"log/slog"
	"net/http"
	"time"

	"durpdeploy/internal/agentserver"
	"durpdeploy/internal/audit"
	"durpdeploy/internal/auth"
	"durpdeploy/internal/handler"
	"durpdeploy/internal/handler/api"
	"durpdeploy/internal/metrics"
	"durpdeploy/internal/repository"
	"durpdeploy/internal/requestmeta"
	"durpdeploy/internal/runner"
	"durpdeploy/static"

	agentproto "github.com/DeveloperDurp/durpdeploy-agent/protocol"
	"github.com/go-chi/chi/v5"
	"github.com/go-chi/chi/v5/middleware"
	"github.com/robfig/cron/v3"
)

func NewAgentRouter(agents *agentserver.Server) http.Handler {
	return NewAgentRouterWithMetrics(agents, nil)
}

func NewAgentRouterWithMetrics(
	agents *agentserver.Server,
	prom *metrics.Metrics,
) http.Handler {
	r := chi.NewRouter()
	if prom != nil {
		r.Use(prom.AgentMiddleware)
	}
	r.Use(agents.Authenticated)
	r.Post(agentproto.PollPath, agents.Poll)
	r.Post(agentproto.StartPath, agents.Start)
	r.Post(agentproto.HeartbeatPath, agents.Heartbeat)
	r.Post(agentproto.LogsPath, agents.Logs)
	r.Post(agentproto.ResultPath, agents.Result)
	r.Post(agentproto.CancelledPath, agents.Cancelled)
	r.Post("/agent/v1/deployments/{id}/artifact", agents.Artifact)
	r.Post(
		"/agent/v1/deployments/{id}/staging/download",
		agents.DownloadStaging,
	)
	r.With(agents.AuditWrites).
		Post("/agent/v1/deployments/{id}/staging/upload", agents.UploadStaging)
	return r
}

// NewMetricsRouter serves GET /metrics for the opt-in dedicated internal
// metrics listener. When an admin disables metrics via UI/API, /metrics
// returns 404.
func NewMetricsRouter(
	repo *repository.Repository,
	prom *metrics.Metrics,
) http.Handler {
	r := chi.NewRouter()
	r.Use(contentTypePolicy)
	r.Use(handler.PanicRecoveryMiddleware)
	r.Get("/metrics", func(w http.ResponseWriter, req *http.Request) {
		enabled, err := repo.MetricsEnabled(req.Context())
		if err != nil {
			http.Error(
				w,
				"could not check metrics settings",
				http.StatusInternalServerError,
			)
			return
		}
		if !enabled {
			http.NotFound(w, req)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		prom.Handler().ServeHTTP(w, req)
	})
	return r
}

func requestLogger(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		ww := middleware.NewWrapResponseWriter(w, r.ProtoMajor)
		next.ServeHTTP(ww, r)
		slog.Info("request",
			"method", r.Method,
			"path", r.URL.Path,
			"status", ww.Status(),
			"duration", time.Since(start).String(),
		)
	})
}

func NewRouter(
	repo *repository.Repository,
	rnr *runner.DeploymentRunner,
	parser cron.Parser,
	authHandler *handler.AuthHandler,
	oidcEnabled ...bool,
) *chi.Mux {
	registerOIDC := len(oidcEnabled) > 0 && oidcEnabled[0]
	return newRouter(repo, rnr, parser, authHandler, nil, registerOIDC, nil)
}

func NewRouterWithAgentManagement(
	repo *repository.Repository,
	rnr *runner.DeploymentRunner,
	parser cron.Parser,
	authHandler *handler.AuthHandler,
	pairing agentserver.PairingManager,
	oidcEnabled bool,
	prom ...*metrics.Metrics,
) *chi.Mux {
	var collector *metrics.Metrics
	if len(prom) > 0 {
		collector = prom[0]
	}
	return newRouter(
		repo,
		rnr,
		parser,
		authHandler,
		pairing,
		oidcEnabled,
		collector,
	)
}

// allow: SIZE_OK — route groups share the protected middleware and handler composition.
func newRouter(
	repo *repository.Repository,
	rnr *runner.DeploymentRunner,
	parser cron.Parser,
	authHandler *handler.AuthHandler,
	pairing agentserver.PairingManager,
	registerOIDC bool,
	prom *metrics.Metrics,
) *chi.Mux {
	if prom == nil {
		var subscribers metrics.SubscriberCounter
		if rnr != nil {
			subscribers = rnr.Broker()
		}
		prom = metrics.New(repo, subscribers)
	}
	r := chi.NewRouter()
	r.Use(middleware.RequestID)
	r.Use(contentTypePolicy)
	trustedProxies, _ := repo.StartupLookup("DURPDEPLOY_TRUSTED_PROXIES")
	r.Use(requestmeta.Middleware(trustedProxies))
	r.Use(requestLogger)
	r.Use(prom.HTTPMiddleware)
	r.Use(browserFramingPolicy)
	r.Use(handler.InternalErrorMiddleware)
	r.Use(handler.PanicRecoveryMiddleware)
	r.Use(handler.WithRequestBodyLimits(repo.ResourceLimits().HTTP))
	r.Use(agentexecution.WithRequestLimits(repo.ResourceLimits().Execution))
	r.Use(passwordFormBodyLimit)
	argoSourceH := handler.NewArgoSourceHandler(repo)
	r.Get("/argocd/sources/{sourceKey}/index.yaml", argoSourceH.Index)
	r.Get(
		"/argocd/sources/{sourceKey}/charts/{chartName}/{version}",
		argoSourceH.Chart,
	)

	// Serve static files from embedded assets (public).
	r.Handle(
		"/static/*",
		static.Handler(),
	)
	r.Get("/favicon.ico", func(w http.ResponseWriter, req *http.Request) {
		http.Redirect(
			w,
			req,
			"/static/icons/favicon.ico",
			http.StatusPermanentRedirect,
		)
	})

	errorHandler := handler.NewErrorHandler()
	r.NotFound(errorHandler.NotFound)
	r.MethodNotAllowed(errorHandler.MethodNotAllowed)

	// System endpoints (public).
	healthH := handler.NewHealthHandler(repo)
	r.Get("/healthz", healthH.Healthz)
	r.Get("/api/v1/healthz", api.EmptyBody(healthH.HealthzAPI))
	r.With(auth.OptionalAuthMiddleware(repo)).
		Get("/docs", handler.Documentation)
	r.With(auth.OptionalAuthMiddleware(repo)).
		Get("/docs/argocd/api-token", handler.ArgoAPITokenGuide)

	// Agent skills discovery (public).
	skillsH := handler.NewSkillsHandler()
	r.Get("/.well-known/skills/index.json", skillsH.IndexV0x1)
	r.Get(
		"/.well-known/skills/durpdeploy/SKILL.md",
		skillsH.ServeSkill,
	)
	r.Get("/.well-known/agent-skills/index.json", skillsH.IndexV2)
	r.Get(
		"/.well-known/agent-skills/durpdeploy/SKILL.md",
		skillsH.ServeSkill,
	)
	r.Head("/.well-known/skills/index.json", skillsH.IndexV0x1)
	r.Head(
		"/.well-known/skills/durpdeploy/SKILL.md",
		skillsH.ServeSkill,
	)
	r.Head("/.well-known/agent-skills/index.json", skillsH.IndexV2)
	r.Head(
		"/.well-known/agent-skills/durpdeploy/SKILL.md",
		skillsH.ServeSkill,
	)

	// Auth endpoints (public).
	r.Get("/login", authHandler.LoginGet)
	r.Post("/login", authHandler.LoginPost)
	r.Get("/login/mfa", authHandler.LoginMFAGet)
	r.With(authHandler.MFARateLimit, webRequestBodyLimit).Post(
		"/login/mfa/totp", authHandler.LoginMFATOTPPost,
	)
	r.With(authHandler.MFARateLimit, webRequestBodyLimit).Post(
		"/login/mfa/recovery", authHandler.LoginMFARecoveryPost,
	)
	r.With(authHandler.MFARateLimit, webRequestBodyLimit).Post(
		"/login/mfa/webauthn/begin", authHandler.LoginMFAWebAuthnBegin,
	)
	r.With(authHandler.MFARateLimit, webRequestBodyLimit).Post(
		"/login/mfa/webauthn/finish", authHandler.LoginMFAWebAuthnFinish,
	)
	r.With(webRequestBodyLimit).Post(
		"/login/mfa/cancel", authHandler.LoginMFACancelPost,
	)
	if registerOIDC {
		r.With(authHandler.OIDCRateLimit).Get(
			"/login/oidc", authHandler.LoginOIDCGet,
		)
		r.Get("/login/oidc/callback", authHandler.LoginOIDCCallbackGet)
		r.Get("/login/oidc/failure", authHandler.LoginOIDCFailureGet)
	}

	// Protected routes: every request must carry a valid session cookie
	// and state-changing requests must carry the CSRF token.
	r.Group(func(pr chi.Router) {
		pr.Use(auth.AuthMiddleware(repo))
		pr.Use(webRequestBodyLimit)
		pr.Use(auth.CSRFMiddleware())
		pr.Use(audit.Middleware(repo))
		exports := handler.NewSecretExportHandler(repo)
		pr.With(auth.RequireRole("admin")).
			Post("/admin/secret-exports", exports.Start)
		pr.With(auth.RequireRole("admin")).
			Get("/admin/secret-exports/{exportId}", exports.Show)
		pr.With(auth.RequireRole("admin")).
			Post("/admin/secret-exports/{exportId}/authorize", exports.Authorize)
		pr.With(auth.RequireRole("admin")).
			Post("/admin/secret-exports/{exportId}/cancel", exports.Cancel)
		pr.With(auth.RequireRole("admin")).
			Post("/admin/secret-exports/{exportId}/download", exports.Download)

		// Home page
		indexHandler := handler.NewIndexHandler(repo)
		pr.Get("/", indexHandler.Index)
		pr.Get("/dashboard/deployments", indexHandler.RefreshDeployments)
		pr.Get("/dashboard/activity",
			api.NewDeploymentHandler(repo, rnr).DeploymentActivity)
		pr.Get("/statistics", indexHandler.Statistics)
		pr.Post("/logout", authHandler.LogoutPost)

		envHandler := handler.NewEnvironmentHandler(repo)
		pr.Get("/environments", envHandler.ListEnvironments)
		pr.Get("/environments/{id}/deployment-windows", envHandler.Windows)
		pr.With(auth.RequireRole("admin")).Post(
			"/environments/{id}/deployment-windows", envHandler.Windows,
		)
		pr.Get("/environments/new", envHandler.NewEnvironment)
		pr.Post("/environments", envHandler.CreateEnvironment)
		pr.Get("/environments/{id}/edit", envHandler.EditEnvironment)
		pr.Put("/environments/{id}", envHandler.UpdateEnvironment)
		pr.With(auth.RequireRole("admin")).
			Delete("/environments/{id}", envHandler.DeleteEnvironment)

		lifecycleH := handler.NewLifecycleHandler(repo)
		lifecycleVariablesH := handler.NewLifecycleVariableHandler(repo)
		lifecycleCredentialsH := handler.NewCredentialHandler(repo, true)
		pr.With(auth.RequireRole("admin")).
			Get("/lifecycles/{id}/credentials/new", lifecycleCredentialsH.List)
		pr.With(auth.RequireRole("admin")).
			Get("/lifecycles/{id}/credentials/{kind}/{credentialId}/edit", lifecycleCredentialsH.List)
		pr.With(auth.RequireRole("admin")).
			Get("/lifecycles/{id}/credentials/{kind}/{credentialId}/delete", lifecycleCredentialsH.List)
		pr.With(auth.RequireRole("admin")).
			Post("/lifecycles/{id}/credentials", lifecycleCredentialsH.Create)
		pr.With(auth.RequireRole("admin")).
			Post("/lifecycles/{id}/credentials/enroll", lifecycleCredentialsH.Enroll)
		pr.With(auth.RequireRole("admin")).
			Post("/lifecycles/{id}/credentials/{kind}/{credentialId}/delete", lifecycleCredentialsH.Delete)
		pr.With(auth.RequireRole("admin")).
			Get("/lifecycles/{id}/credentials", lifecycleCredentialsH.List)
		pr.With(auth.RequireRole("admin")).
			Post("/lifecycles/{id}/credentials/{kind}/{credentialId}", lifecycleCredentialsH.Save)
		pr.With(auth.RequireRole("admin")).
			Get("/lifecycles/{id}/variables", lifecycleVariablesH.List)
		pr.With(auth.RequireRole("admin")).
			Post("/lifecycles/{id}/variables", lifecycleVariablesH.Save)
		pr.With(auth.RequireRole("admin")).
			Get("/lifecycles/{id}/variables/{varId}/edit", lifecycleVariablesH.Edit)
		pr.With(auth.RequireRole("admin")).
			Put("/lifecycles/{id}/variables/{varId}", lifecycleVariablesH.Save)
		pr.With(auth.RequireRole("admin")).
			Delete("/lifecycles/{id}/variables/{varId}", lifecycleVariablesH.Delete)
		pr.Get("/lifecycles", lifecycleH.ListLifecycles)
		pr.Get("/lifecycles/new", lifecycleH.NewLifecycle)
		pr.Post("/lifecycles", lifecycleH.CreateLifecycle)
		pr.Get("/lifecycles/{id}", lifecycleH.GetLifecycle)
		pr.Get("/lifecycles/{id}/edit", lifecycleH.EditLifecycle)
		pr.Post("/lifecycles/{id}", lifecycleH.SaveLifecycle)
		pr.With(auth.RequireRole("admin")).
			Post("/lifecycles/{id}/stages", lifecycleH.AddStage)
		pr.With(auth.RequireRole("admin")).
			Post("/lifecycles/{id}/stages/reorder", lifecycleH.ReorderStage)
		pr.With(auth.RequireRole("admin")).Patch(
			"/lifecycles/{id}/stages/{stageId}",
			lifecycleH.UpdateLifecycleStage,
		)
		pr.With(auth.RequireRole("admin")).Post(
			"/lifecycles/{id}/stages/{stageId}/delete",
			lifecycleH.DeleteStage,
		)

		gitStepH := api.NewStepHandler(repo)
		ph := handler.NewProjectHandler(repo, gitStepH.GitStepsPanel)
		pr.Get("/projects", ph.ListProjects)
		pr.Get("/projects/new", ph.NewProject)
		pr.Post("/projects", ph.CreateProject)
		pr.With(auth.RequireRole("admin", "maintainer")).
			Get("/project-groups", ph.ManageProjectGroups)
		pr.With(auth.RequireRole("admin")).
			Post("/project-groups", ph.SaveProjectGroup)
		pr.With(auth.RequireRole("admin")).
			Post("/project-groups/{id}/delete", ph.DeleteProjectGroup)
		projectTemplatesH := handler.NewProjectTemplateHandler(repo)
		pr.Get("/project-templates", projectTemplatesH.List)
		libraryH := handler.NewTemplateLibraryHandler(repo)
		pr.Get("/template-library", libraryH.List)
		pr.Get("/template-library/{slug}", libraryH.Preview)

		tokensH := handler.NewTokensHandler(repo)
		pr.Get("/settings/tokens", tokensH.MyTokens)
		pr.Post("/settings/tokens", tokensH.MyTokensPost)
		pr.Post("/settings/tokens/{id}/scope", tokensH.MyTokensScope)
		pr.Post("/settings/tokens/{id}/revoke", tokensH.MyTokensRevoke)

		profileH := handler.NewProfileHandler(repo)
		pr.Get("/settings/profile", profileH.GetProfile)
		pr.Post("/settings/profile", profileH.UpdateProfile)

		pr.Get("/settings/security", authHandler.SecurityGet)
		pr.Post("/settings/security/password", authHandler.SecurityPasswordPost)
		pr.Get("/settings/version", handler.Version)
		pr.Get("/settings/security/reauth", authHandler.SecurityReauthGet)
		pr.Post("/settings/security/reauth", authHandler.SecurityReauthPost)
		if registerOIDC {
			pr.Get(
				"/settings/security/reauth/oidc",
				authHandler.SecurityReauthOIDCGet,
			)
		}
		pr.Post(
			"/settings/security/reauth/totp",
			authHandler.SecurityReauthTOTPPost,
		)
		pr.Post(
			"/settings/security/reauth/recovery",
			authHandler.SecurityReauthRecoveryPost,
		)
		pr.Post(
			"/settings/security/recovery/continue",
			authHandler.SecurityRecoveryContinuePost,
		)
		pr.Post(
			"/settings/security/reauth/webauthn/begin",
			authHandler.SecurityReauthWebAuthnBegin,
		)
		pr.Post(
			"/settings/security/reauth/webauthn/finish",
			authHandler.SecurityReauthWebAuthnFinish,
		)
		pr.Post(
			"/settings/security/totp/begin",
			authHandler.SecurityTOTPBeginPost,
		)
		pr.Post(
			"/settings/security/totp/confirm",
			authHandler.SecurityTOTPConfirmPost,
		)
		pr.Post(
			"/settings/security/passkeys/begin",
			authHandler.SecurityPasskeyBeginPost,
		)
		pr.Post(
			"/settings/security/passkeys/finish",
			authHandler.SecurityPasskeyFinishPost,
		)
		pr.Get(
			"/settings/security/passkeys/test",
			authHandler.SecurityPasskeyTestGet,
		)
		pr.Post(
			"/settings/security/passkeys/test/begin",
			authHandler.SecurityPasskeyTestBeginPost,
		)
		pr.Post(
			"/settings/security/passkeys/test/finish",
			authHandler.SecurityPasskeyTestFinishPost,
		)
		pr.Post(
			"/settings/security/passkeys/test/cancel",
			authHandler.SecurityPasskeyTestCancelPost,
		)
		pr.Post(
			"/settings/security/passkeys/rename",
			authHandler.SecurityPasskeyRenamePost,
		)
		pr.Post(
			"/settings/security/passkeys/delete",
			authHandler.SecurityPasskeyDeletePost,
		)
		pr.Post(
			"/settings/security/recovery/regenerate",
			authHandler.SecurityRecoveryRegeneratePost,
		)
		pr.Post("/settings/security/disable", authHandler.SecurityDisablePost)

		sh := handler.NewStepHandler(repo)

		sth := handler.NewStepTemplateHandler(repo)
		pr.Get("/templates", sth.ListTemplates)
		pr.Get("/templates/new", sth.NewTemplateForm)
		pr.With(auth.RequireRole("admin", "maintainer")).
			Get("/templates/project-source", projectTemplatesH.Sources)
		pr.Post("/templates", sth.CreateTemplate)
		pr.Get("/templates/{id}/edit", sth.EditTemplateForm)
		pr.Put("/templates/{id}", sth.UpdateTemplate)
		pr.Delete("/templates/{id}", sth.DeleteTemplate)
		pr.Get("/templates/{id}/history", sth.ListTemplateHistory)

		vh := handler.NewVariableHandler(repo)

		rh := handler.NewReleaseHandler(repo, handler.ReleaseGitHooks{
			ReviewPanel: gitStepH.ReleaseGitReviewPanel,
			Check:       gitStepH.CheckReleaseGit,
			ApplyImport: gitStepH.ApplyGitImportInTx,
		}).SetRunner(rnr)

		dh := handler.NewDeploymentHandler(repo, rnr)
		artifactGateH := handler.NewArtifactGateHandler(repo, rnr)
		pr.Get("/deployments", dh.ListDeployments)

		lhH := handler.NewLintHandler()
		pr.Post("/api/lint", lhH.LintScript)

		sdh := handler.NewScheduledDeploymentHandler(repo, parser)
		runbookH := handler.NewRunbookHandler(repo, rnr)

		lh := handler.NewLogHandler(rnr.Broker(), repo)

		// Deployment detail/action/log routes: the `{id}` param is a
		// deployment id, not a project id, so membership is enforced via
		// RequireDeploymentProjectAccess (resolves deployment -> release
		// -> project) rather than RequireProjectAccess.
		pr.Group(func(dpr chi.Router) {
			dpr.Use(auth.RequireDeploymentProjectAccess(repo))

			dpr.Get("/deployments/{id}", dh.GetDeployment)
			dpr.Get("/deployments/{id}/status", dh.GetDeploymentStatus)
			dpr.Get("/deployments/{id}/artifact-gates", artifactGateH.List)
			dpr.Get(
				"/deployments/{id}/artifact-gates/{stepIndex}/review",
				artifactGateH.Review,
			)
			dpr.Get(
				"/deployments/{id}/artifact-gates/{stepIndex}/artifact",
				artifactGateH.Download,
			)
			dpr.Post(
				"/deployments/{id}/artifact-gates/{stepIndex}/approve",
				artifactGateH.Approve,
			)
			dpr.Post(
				"/deployments/{id}/artifact-gates/{stepIndex}/reject",
				artifactGateH.Reject,
			)
			dpr.Post("/deployments/{id}/cancel", dh.CancelDeployment)
			dpr.Post("/deployments/{id}/approve", dh.ApproveDeployment)
			dpr.With(auth.RequireRole("admin")).
				Post("/deployments/{id}/run-now", dh.RunNow)
			dpr.Post("/deployments/{id}/redeploy", dh.RedeployDeployment)
			dpr.Get("/deployments/{id}/rollback", dh.RollbackConfirmation)
			dpr.Post("/deployments/{id}/rollback", dh.RollbackDeployment)
			dpr.Get("/deployments/{id}/verification", dh.GetVerification)

			dpr.Get("/deployments/{id}/logs/page", lh.Page)
			dpr.Get("/deployments/{id}/logs/stream", lh.StreamLogs)
			dpr.Get("/deployments/{id}/logs.txt", lh.ExportLogs)
		})

		pr.With(auth.RequireDeploymentStepRetryAccessNotFound(repo)).Post(
			"/deployments/{id}/steps/{stepIndex}/retry",
			dh.RetryDeploymentStep,
		)
		pr.With(auth.RequireProjectAccessNotFound(repo)).Post(
			"/projects/{id}/runbooks/{runbookId}/delete", runbookH.Delete,
		)

		// Project-scoped routes: every /projects/{id}/... request must
		// pass the per-project membership check (global admins bypass).
		// Routes that are NOT under /projects/{id}/ (project list/new,
		// templates, deployments, logs) stay on pr above.
		pr.Group(func(ppr chi.Router) {
			ppr.Use(auth.RequireProjectAccess(repo))
			ppr.Get(
				"/projects/{id}/deployment-windows",
				envHandler.ProjectWindows,
			)
			ppr.Get(
				"/projects/{id}/environments/{envId}/deployment-windows",
				envHandler.Windows,
			)
			ppr.Post(
				"/projects/{id}/environments/{envId}/deployment-windows",
				envHandler.Windows,
			)
			ppr.Get("/projects/{id}/template-library", libraryH.List)
			ppr.Get("/projects/{id}/template-library/{slug}", libraryH.Preview)
			ppr.Post(
				"/projects/{id}/template-library/{slug}/apply",
				libraryH.Apply,
			)
			ppr.Get("/projects/{id}/project-templates", projectTemplatesH.List)
			ppr.Get(
				"/projects/{id}/project-templates/new",
				projectTemplatesH.Form,
			)
			ppr.Post("/projects/{id}/project-templates", projectTemplatesH.Save)
			ppr.Get(
				"/projects/{id}/project-templates/{templateId}",
				projectTemplatesH.Preview,
			)
			ppr.Post(
				"/projects/{id}/project-templates/{templateId}/projects",
				projectTemplatesH.Apply,
			)
			artifactH := handler.NewArtifactHandler(repo)
			argoH := handler.NewArgoHandler(repo, rnr)
			ppr.Get("/projects/{id}/argocd/application", argoH.PackageForm)
			ppr.Post("/projects/{id}/argocd/application", argoH.SavePackage)
			ppr.Post(
				"/projects/{id}/argocd/application-plan",
				argoH.PreparePackage,
			)
			ppr.Get("/projects/{id}/argocd", argoH.Page)
			ppr.Get("/projects/{id}/argocd/resources", argoH.Component)
			ppr.Get(
				"/projects/{id}/argocd/resources/manifest",
				argoH.Manifest,
			)
			ppr.Get(
				"/projects/{id}/argocd/deployments/{resourceName}",
				argoH.Workload,
			)
			ppr.Get("/projects/{id}/argocd/edit", argoH.Form)
			ppr.With(auth.RequireRole("admin")).Get(
				"/projects/{id}/argocd/target-options", argoH.TargetOptions,
			)
			ppr.Get(
				"/projects/{id}/argocd/release-context",
				argoH.ReleaseContext,
			)
			ppr.Post("/projects/{id}/argocd/connection", argoH.Save)
			ppr.Post("/projects/{id}/argocd/connection/delete", argoH.Delete)
			ppr.Get("/projects/{id}/argocd/sync", argoH.SyncForm)
			ppr.Post("/projects/{id}/argocd/sync", argoH.Sync)
			ppr.Get("/projects/{id}/argocd/syncs/{syncId}", argoH.Record)
			credentialsH := handler.NewCredentialHandler(repo, false)
			ppr.Get("/projects/{id}/credentials/new", credentialsH.List)
			ppr.Get(
				"/projects/{id}/credentials/{kind}/{credentialId}/edit",
				credentialsH.List,
			)
			ppr.Get(
				"/projects/{id}/credentials/{kind}/{credentialId}/delete",
				credentialsH.List,
			)
			ppr.Post("/projects/{id}/credentials", credentialsH.Create)
			ppr.Post("/projects/{id}/credentials/enroll", credentialsH.Enroll)
			ppr.Post(
				"/projects/{id}/credentials/{kind}/{credentialId}/delete",
				credentialsH.Delete,
			)
			ppr.Get("/projects/{id}/credentials", credentialsH.List)
			ppr.Post(
				"/projects/{id}/credentials/{kind}/{credentialId}",
				credentialsH.Save,
			)
			ppr.Get("/projects/{id}/package-repository", artifactH.Get)
			ppr.Get("/projects/{id}/package-repository/edit", artifactH.Form)
			ppr.Post("/projects/{id}/package-repository", artifactH.Save)
			ppr.Post(
				"/projects/{id}/package-repository/delete",
				artifactH.Delete,
			)
			ppr.Post("/projects/{id}/package-repository/test", artifactH.Test)

			ppr.Get("/projects/{id}", ph.GetProject)
			ppr.Get("/projects/{id}/deployments", dh.ListProjectDeployments)
			ppr.Get(
				"/projects/{id}/deployments/{deploymentId}",
				dh.GetProjectDeployment,
			)
			ppr.Post("/projects/{id}/group", ph.MoveProjectGroup)
			ppr.Get("/projects/{id}/edit", ph.EditProject)
			ppr.Put("/projects/{id}", ph.UpdateProject)
			ppr.Delete("/projects/{id}", ph.DeleteProject)
			ppr.Get("/projects/{id}/notifications", ph.GetProjectNotifications)
			ppr.Post(
				"/projects/{id}/notifications",
				ph.UpdateProjectNotifications,
			)

			ppr.Get("/projects/{id}/steps", sh.ListSteps)
			ppr.Get("/projects/{id}/steps-page", sh.StepsPage)
			ppr.Get("/projects/{id}/git-steps", gitStepH.GitStepsPage)
			ppr.Post(
				"/projects/{id}/steps/git-source",
				gitStepH.SaveGitSourceWeb,
			)
			ppr.Post(
				"/projects/{id}/steps/git-source/disconnect",
				gitStepH.DisconnectGitSourceWeb,
			)
			ppr.Post(
				"/projects/{id}/steps/git-check",
				gitStepH.CheckGitStepsWeb,
			)
			ppr.Post(
				"/projects/{id}/steps/git-import",
				gitStepH.ApproveGitStepsWeb,
			)
			ppr.Get("/projects/{id}/steps/git-export", gitStepH.ExportGitSteps)
			ppr.Post(
				"/projects/{id}/steps/git-export/push",
				gitStepH.PushGitStepsWeb,
			)
			ppr.Post("/projects/{id}/ansible/preview", sh.PreviewAnsible)
			ppr.Get("/projects/{id}/ansible/credentials", sh.AnsibleCredentials)
			ppr.Get("/projects/{id}/steps/new", sh.NewStepForm)
			ppr.Post("/projects/{id}/steps", sh.CreateStep)
			ppr.Get("/projects/{id}/steps/{stepId}/edit", sh.EditStepForm)
			ppr.Put("/projects/{id}/steps/{stepId}", sh.UpdateStep)
			ppr.Delete("/projects/{id}/steps/{stepId}", sh.DeleteStep)
			ppr.Patch("/projects/{id}/steps/reorder", sh.ReorderStep)

			ppr.Get("/projects/{id}/templates-picker", sth.TemplatesPicker)
			ppr.Post(
				"/projects/{id}/steps/from-template/{templateId}",
				sth.InsertTemplate,
			)
			ppr.Post(
				"/projects/{id}/steps/{stepId}/save-as-template",
				sth.SaveStepAsTemplate,
			)

			ppr.Get("/projects/{id}/variables", vh.ListVariables)
			ppr.Get("/projects/{id}/variables/available", vh.Available)
			ppr.Post("/projects/{id}/variables", vh.CreateVariable)
			ppr.Get("/projects/{id}/variables/{varId}/edit", vh.EditVariable)
			ppr.Get(
				"/projects/{id}/variables/{varId}/group",
				vh.EditVariableGroup,
			)
			ppr.Post(
				"/projects/{id}/variables/{varId}/group",
				vh.SaveVariableGroup,
			)
			ppr.Put("/projects/{id}/variables/{varId}", vh.UpdateVariable)
			ppr.Delete("/projects/{id}/variables/{varId}", vh.DeleteVariable)

			ppr.Get("/projects/{id}/releases", rh.ListReleases)
			ppr.Get("/projects/{id}/releases/new", rh.NewRelease)
			ppr.Post("/projects/{id}/releases", rh.CreateRelease)
			ppr.Get("/projects/{id}/releases/{releaseId}", rh.GetRelease)
			ppr.Delete("/projects/{id}/releases/{releaseId}", rh.DeleteRelease)
			ppr.Post(
				"/projects/{id}/releases/{releaseId}/refresh",
				rh.RefreshRelease,
			)

			ppr.Get("/projects/{id}/deploy", dh.NewDeploymentPage)
			ppr.Post("/projects/{id}/deploy", dh.ScheduleDeployment)

			rolloutH := handler.NewRolloutHandler(repo, rnr)
			ppr.Get("/projects/{id}/rollouts", rolloutH.List)
			ppr.Post("/projects/{id}/rollouts", rolloutH.Create)
			ppr.Get("/projects/{id}/rollouts/{rolloutId}", rolloutH.Get)
			ppr.Get(
				"/projects/{id}/rollouts/{rolloutId}/status",
				rolloutH.Status,
			)
			ppr.Post(
				"/projects/{id}/rollouts/{rolloutId}/pause",
				rolloutH.Control("pause"),
			)
			ppr.Post(
				"/projects/{id}/rollouts/{rolloutId}/resume",
				rolloutH.Control("resume"),
			)
			ppr.Post(
				"/projects/{id}/rollouts/{rolloutId}/redeploy",
				rolloutH.Control("redeploy"),
			)
			ppr.Post(
				"/projects/{id}/rollouts/{rolloutId}/cancel",
				rolloutH.Control("cancel"),
			)

			ppr.Get("/projects/{id}/schedules", sdh.List)
			ppr.Get("/projects/{id}/schedules/new", sdh.NewForm)
			ppr.Post("/projects/{id}/schedules", sdh.Create)
			ppr.Get("/projects/{id}/schedules/{schedId}/edit", sdh.EditForm)
			ppr.Put("/projects/{id}/schedules/{schedId}", sdh.Update)
			ppr.Delete("/projects/{id}/schedules/{schedId}", sdh.Delete)
			ppr.Post("/projects/{id}/schedules/{schedId}/toggle", sdh.Toggle)
			ppr.Post(
				"/projects/{id}/runbooks/{runbookId}/schedules/{scheduleId}/resume",
				runbookH.ResumeSchedule,
			)
			ppr.Post(
				"/projects/{id}/runbooks/{runbookId}/schedules/{scheduleId}/pause",
				runbookH.PauseSchedule,
			)
			ppr.Post(
				"/projects/{id}/runbooks/git-import",
				gitStepH.WebImportGitRunbooks,
			)
			ppr.Post(
				"/projects/{id}/runbooks/git-export/push",
				gitStepH.WebPushGitRunbooks,
			)
			ppr.Get(
				"/projects/{id}/runbooks/git-export",
				gitStepH.ExportGitRunbooks,
			)
			ppr.Get("/projects/{id}/runbooks", runbookH.List)
			ppr.Get("/projects/{id}/runbooks/new", runbookH.Form)
			ppr.Post("/projects/{id}/runbooks", runbookH.Save)
			ppr.Get(
				"/projects/{id}/runbooks/executions/{executionId}",
				runbookH.Execution,
			)
			ppr.Get(
				"/projects/{id}/runbooks/executions/{executionId}/status",
				runbookH.Status,
			)
			ppr.Get(
				"/projects/{id}/runbooks/executions/{executionId}/logs/stream",
				runbookH.StreamLogs,
			)
			ppr.Get(
				"/projects/{id}/runbooks/executions/{executionId}/logs.txt",
				runbookH.ExportLogs,
			)
			ppr.Post(
				"/projects/{id}/runbooks/executions/{executionId}/cancel",
				runbookH.Cancel,
			)
			ppr.Post(
				"/projects/{id}/runbooks/executions/{executionId}/retry",
				runbookH.Retry,
			)
			ppr.With(auth.RequireRole("admin")).Post(
				"/projects/{id}/runbooks/executions/{executionId}/approve", runbookH.Approve,
			)
			ppr.Get("/projects/{id}/runbooks/{runbookId}", runbookH.Detail)
			ppr.Get("/projects/{id}/runbooks/{runbookId}/edit", runbookH.Form)
			ppr.Post("/projects/{id}/runbooks/{runbookId}/save", runbookH.Save)
			ppr.Post(
				"/projects/{id}/runbooks/{runbookId}/execute",
				runbookH.Execute,
			)
			ppr.Post(
				"/projects/{id}/runbooks/{runbookId}/schedules",
				runbookH.Schedule,
			)
			ppr.Post(
				"/projects/{id}/runbooks/{runbookId}/schedules/{scheduleId}/disable",
				runbookH.DisableSchedule,
			)

			mh := handler.NewProjectMembersHandler(repo)
			ppr.Get("/projects/{id}/members", mh.ListMembers)
			ppr.Post("/projects/{id}/members", mh.AddMember)
			ppr.Put("/projects/{id}/members/{userId}", mh.UpdateMemberRole)
			ppr.Delete("/projects/{id}/members/{userId}", mh.RemoveMember)

			agh := handler.NewAccessGroupsHandler(repo)
			ppr.Post("/projects/{id}/access-groups", agh.AssignProjectGroup)
			ppr.Put(
				"/projects/{id}/access-groups/{groupId}",
				agh.UpdateProjectGroupRole,
			)
			ppr.Delete(
				"/projects/{id}/access-groups/{groupId}",
				agh.RemoveProjectGroup,
			)
		})

		// Admin-only sub-group. RequireRole gates every /admin/* route so
		// non-admin roles get 403 without touching the handlers.
		pr.Group(func(ar chi.Router) {
			ar.Use(auth.RequireRole("admin"))
			argoInstancesH := handler.NewArgoInstanceHandler(repo)
			const argoInstancesPath = "/admin/argocd/instances"
			const argoInstancePath = argoInstancesPath + "/{id}"
			ar.Get(argoInstancesPath, argoInstancesH.List)
			ar.Post(argoInstancesPath, argoInstancesH.Create)
			ar.Get(argoInstancePath, argoInstancesH.Detail)
			ar.Post(argoInstancePath+"/name", argoInstancesH.Rename)
			ar.Post(argoInstancePath+"/delete", argoInstancesH.Delete)
			ar.Post(argoInstancePath+"/credentials/{credentialID}/rotate",
				argoInstancesH.RotateCredential)
			agentsH := handler.NewAgentsHandler(repo, pairing)
			ar.Get("/admin/agents", agentsH.List)
			ar.Post("/admin/agents/pair", agentsH.Pair)
			ar.Get(
				"/admin/agents/pair/{challengeID}",
				agentsH.ConfirmPair,
			)
			ar.Post(
				"/admin/agents/pair/{challengeID}/approve",
				agentsH.ApprovePair,
			)
			ar.Post(
				"/admin/agents/pair/{challengeID}/deny",
				agentsH.DenyPair,
			)
			ar.Get("/admin/agents/{id}", agentsH.Detail)
			ar.Post("/admin/agents/{id}/name", agentsH.UpdateName)
			ar.Post("/admin/agents/{id}/retry-pair", agentsH.RetryPair)
			ar.Post("/admin/agents/{id}/revoke", agentsH.Revoke)
			ar.Post("/admin/agents/{id}/delete", agentsH.Delete)
			ar.Post("/admin/agents/{id}/drain", agentsH.Drain)
			ar.Post("/admin/agents/{id}/resume", agentsH.Resume)
			ar.Post("/admin/agents/{id}/labels", agentsH.AddLabel)
			ar.Post("/admin/agents/{id}/labels/delete", agentsH.DeleteLabel)
			ar.Post(
				"/admin/agents/{id}/environments",
				agentsH.AddEnvironmentLabel,
			)
			ar.Post(
				"/admin/agents/{id}/environments/delete",
				agentsH.DeleteEnvironmentLabel,
			)
			adminH := handler.NewAdminHandler(repo)
			ar.Get("/admin/audit", adminH.ListAudit)
			ar.Get("/admin/maintenance", adminH.QueueMaintenance)
			ar.Post(
				"/admin/maintenance/deployments/{id}/reconcile",
				adminH.ReconcileDeploymentQueue,
			)
			ar.Post(
				"/admin/maintenance/deployments/{id}/resolve",
				adminH.ResolveDeploymentQueue,
			)
			ar.Get("/admin/notifications", adminH.ListNotifications)
			ar.Get(
				"/admin/notifications/settings",
				adminH.GetNotificationSettings,
			)
			ar.Post(
				"/admin/notifications/settings",
				adminH.UpdateNotificationSettings,
			)
			ar.Get("/admin/metrics", adminH.GetMetricsSettings)
			ar.Post("/admin/metrics", adminH.UpdateMetricsSettings)

			usersH := handler.NewUsersHandler(repo)
			ar.Get("/admin/users", usersH.ListUsers)
			ar.Get("/admin/users/new", usersH.NewUserForm)
			ar.Post("/admin/users", usersH.CreateUser)
			ar.Get("/admin/users/{id}/edit", usersH.EditUserForm)
			ar.Put("/admin/users/{id}", usersH.UpdateUser)
			ar.Delete("/admin/users/{id}", usersH.DeleteUser)
			ar.Post(
				"/admin/users/{id}/mfa-reset",
				authHandler.AdminMFAResetPost,
			)
			ar.Get(
				"/admin/users/{id}/preferences",
				profileH.GetAdminUserPreferences,
			)
			ar.Post(
				"/admin/users/{id}/preferences",
				profileH.UpdateAdminUserPreferences,
			)

			agh := handler.NewAccessGroupsHandler(repo)
			ar.Get("/admin/access-groups", agh.ListGroups)
			ar.Post("/admin/access-groups", agh.CreateGroup)
			ar.Get("/admin/access-groups/{groupId}", agh.Detail)
			ar.Post("/admin/access-groups/{groupId}", agh.UpdateGroup)
			ar.Put("/admin/access-groups/{groupId}", agh.UpdateGroup)
			ar.Post("/admin/access-groups/{groupId}/delete", agh.DeleteGroup)
			ar.Delete("/admin/access-groups/{groupId}", agh.DeleteGroup)
			ar.Post("/admin/access-groups/{groupId}/members", agh.AddMember)
			ar.Delete(
				"/admin/access-groups/{groupId}/members/{userId}",
				agh.RemoveMember,
			)
			ar.Post(
				"/admin/access-groups/{groupId}/oidc-mappings",
				agh.CreateMapping,
			)
			ar.Post(
				"/admin/access-groups/{groupId}/oidc-mappings/{mappingId}",
				agh.UpdateMapping,
			)
			ar.Put(
				"/admin/access-groups/{groupId}/oidc-mappings/{mappingId}",
				agh.UpdateMapping,
			)
			ar.Post(
				"/admin/access-groups/{groupId}/oidc-mappings/{mappingId}/delete",
				agh.DeleteMapping,
			)
			ar.Delete(
				"/admin/access-groups/{groupId}/oidc-mappings/{mappingId}",
				agh.DeleteMapping,
			)

			webTokensH := handler.NewTokensHandler(repo)
			ar.Get("/admin/tokens", webTokensH.AdminTokens)
			ar.Post("/admin/tokens/{id}/revoke", webTokensH.AdminTokensRevoke)
			ar.Get(
				"/admin/users/{id}/tokens",
				webTokensH.AdminUserTokens,
			)
			ar.Post(
				"/admin/users/{id}/tokens",
				webTokensH.AdminUserTokensPost,
			)
			ar.Post(
				"/admin/users/{id}/tokens/{tokenId}/scope",
				webTokensH.AdminUserTokensScope,
			)
			ar.Post(
				"/admin/users/{id}/tokens/{tokenId}/revoke",
				webTokensH.AdminUserTokensRevoke,
			)
		})
	})

	// API v1 group — token-auth only, no CSRF, no session cookies.
	// Healthz is mounted above on the root mux so it stays public.
	r.Route("/api/v1", func(ar chi.Router) {
		ar.Use(api.LintNoStore)
		ar.Use(auth.ApiTokenMiddleware(repo))
		ar.Use(auth.TokenScopeMiddleware())
		ar.Use(auth.WriteBlockMiddleware())
		ar.Use(api.RequestBodyLimit)
		ar.Use(audit.Middleware(repo))
		lintH := api.NewLintHandler()
		ar.With(auth.RequireRole("viewer", "deployer", "maintainer", "admin")).
			Post("/lint", lintH.Analyze)
		exports := handler.NewSecretExportHandler(repo)
		ar.With(auth.RequireRole("admin")).
			Post("/admin/secret-exports", exports.APIStart)
		ar.With(auth.RequireRole("admin")).
			Post("/admin/secret-exports/{exportId}/download", exports.APIDownload)

		// JSON 404/405 so unmatched /api/v1/* paths return a JSON
		// error envelope rather than the web HTML 404 page (which
		// would leak the navbar/footer to API clients).
		ar.NotFound(api.NotFoundJSON)
		ar.MethodNotAllowed(api.MethodNotAllowedJSON)

		tokensH := api.NewAPITokenHandler(repo)
		passkeysH := api.NewSecurityPasskeysHandler(repo)
		ar.Get("/security/passkeys", passkeysH.List)
		ar.Get("/version", api.EmptyBody(api.Version))

		// Admin-only sub-group.
		ar.Group(func(aar chi.Router) {
			aar.Use(auth.RequireRole("admin"))
			argoInstancesH := api.NewArgoInstanceHandler(repo)
			const argoInstancesPath = "/admin/argocd/instances"
			const argoInstancePath = argoInstancesPath + "/{id}"
			aar.Get(argoInstancesPath, argoInstancesH.List)
			aar.Post(argoInstancesPath, argoInstancesH.Create)
			aar.Get(argoInstancePath, argoInstancesH.Detail)
			aar.Get(argoInstancePath+"/clusters", argoInstancesH.Clusters)
			aar.Put(argoInstancePath, argoInstancesH.Rename)
			aar.Delete(argoInstancePath, api.EmptyBody(argoInstancesH.Delete))
			aar.Put(argoInstancePath+"/credentials/{credentialID}",
				argoInstancesH.RotateCredential)
			aar.Post(argoInstancePath+"/grants", argoInstancesH.CreateGrant)
			aar.Delete(argoInstancePath+"/grants/{grantID}",
				api.EmptyBody(argoInstancesH.RevokeGrant))
			dsn, _ := repo.StartupLookup("DURPDEPLOY_DB")
			databaseSecurityH := api.NewDatabaseSecurityHandler(dsn)
			aar.Get("/admin/database-security", databaseSecurityH.Get)
			agentsH := api.NewAgentHandler(repo, pairing)
			aar.Get("/admin/agents", agentsH.ListAgents)
			aar.Post("/admin/agents/pair", agentsH.PairAgent)
			aar.Get("/admin/agents/{id}", agentsH.GetAgent)
			aar.Delete(
				"/admin/agents/{id}",
				api.EmptyBody(agentsH.DeleteAgent),
			)
			aar.Post(
				"/admin/agents/{id}/retry-pair",
				agentsH.RetryPairAgent,
			)
			aar.Post(
				"/admin/agents/{id}/revoke",
				api.EmptyBody(agentsH.RevokeAgent),
			)
			aar.Post(
				"/admin/agents/{id}/drain",
				api.EmptyBody(agentsH.DrainAgent),
			)
			aar.Post(
				"/admin/agents/{id}/resume",
				api.EmptyBody(agentsH.ResumeAgent),
			)
			aar.Post("/admin/agents/{id}/labels", agentsH.AddLabel)
			aar.Delete("/admin/agents/{id}/labels", agentsH.DeleteLabel)
			aar.Post("/admin/agents/{id}/environments", agentsH.AddEnvironment)
			aar.Delete(
				"/admin/agents/{id}/environments",
				agentsH.DeleteEnvironment,
			)
			aar.Get("/admin/tokens", tokensH.ListAllTokens)
			aar.Delete(
				"/admin/tokens/{id}",
				api.EmptyBody(tokensH.RevokeAnyToken),
			)

			adminH := api.NewAdminHandler(repo)
			aar.Get("/admin/resource-config", adminH.ResourceConfig)
			aar.Get("/admin/audit", adminH.AuditLog)
			aar.Get("/admin/stats", adminH.Stats)
			metricsH := api.NewMetricsHandler(repo, prom)
			aar.Get("/admin/metrics", metricsH.ServeMetrics)
			aar.Get("/admin/metrics/settings", metricsH.GetSettings)
			aar.Put("/admin/metrics/settings", metricsH.UpdateSettings)
			aar.Post("/admin/maintenance", api.EmptyBody(adminH.Maintenance))
			aar.Post("/admin/maintenance/deployments/{id}/reconcile",
				api.EmptyBody(adminH.ReconcileDeploymentQueue))
			aar.Post(
				"/admin/maintenance/deployments/{id}/resolve",
				adminH.ResolveDeploymentQueue,
			)
			aar.Get("/admin/db-tables", adminH.DbTables)
			aar.Get("/admin/notifications", adminH.ListNotifications)
			aar.Get(
				"/admin/notifications/settings",
				adminH.GetNotificationSettings,
			)
			aar.Put(
				"/admin/notifications/settings",
				adminH.UpdateNotificationSettings,
			)

			// /admin/users is the only path — the spec and router agree.
			// /users/me is mounted separately below so any authenticated
			// caller can see who they are.
			usersH := api.NewUserHandler(repo)
			aar.Get("/admin/users", usersH.ListUsers)
			aar.Post("/admin/users", usersH.CreateUser)
			aar.Get("/admin/users/{id}", usersH.GetUser)
			aar.Put("/admin/users/{id}", usersH.UpdateUser)
			aar.Delete("/admin/users/{id}", api.EmptyBody(usersH.DeleteUser))
			aar.Get(
				"/admin/users/{id}/preferences",
				usersH.GetAdminUserPreferences,
			)
			aar.Put(
				"/admin/users/{id}/preferences",
				usersH.UpdateAdminUserPreferences,
			)
			aar.Get(
				"/admin/users/{id}/tokens",
				tokensH.ListAdminUserTokens,
			)
			aar.Post(
				"/admin/users/{id}/tokens",
				tokensH.CreateAdminUserToken,
			)
			aar.Patch(
				"/admin/users/{id}/tokens/{tokenId}",
				tokensH.UpdateAdminUserTokenScope,
			)
			aar.Delete(
				"/admin/users/{id}/tokens/{tokenId}",
				api.EmptyBody(tokensH.RevokeAdminUserToken),
			)

			apiAGH := api.NewAccessGroupHandler(repo)
			aar.Get("/access-groups", apiAGH.ListGroups)
			aar.Post("/access-groups", apiAGH.CreateGroup)
			aar.Get("/access-groups/{groupId}", apiAGH.GetGroup)
			aar.Put("/access-groups/{groupId}", apiAGH.UpdateGroup)
			aar.Delete(
				"/access-groups/{groupId}",
				api.EmptyBody(apiAGH.DeleteGroup),
			)
			aar.Get("/access-groups/{groupId}/members", apiAGH.ListMembers)
			aar.Post("/access-groups/{groupId}/members", apiAGH.AddMember)
			aar.Delete(
				"/access-groups/{groupId}/members/{userId}",
				api.EmptyBody(apiAGH.RemoveMember),
			)
			aar.Get(
				"/access-groups/{groupId}/oidc-mappings",
				apiAGH.ListMappings,
			)
			aar.Post(
				"/access-groups/{groupId}/oidc-mappings",
				apiAGH.CreateMapping,
			)
			aar.Put(
				"/access-groups/{groupId}/oidc-mappings/{mappingId}",
				apiAGH.UpdateMapping,
			)
			aar.Delete(
				"/access-groups/{groupId}/oidc-mappings/{mappingId}",
				api.EmptyBody(apiAGH.DeleteMapping),
			)
		})

		ar.Post("/tokens", tokensH.CreateToken)
		ar.Get("/tokens", tokensH.ListTokens)
		ar.Patch("/tokens/{id}", tokensH.UpdateScope)
		ar.Delete("/tokens/{id}", api.EmptyBody(tokensH.RevokeToken))
		ar.Get("/execute-grants", tokensH.ListExecuteGrants)

		apiProjH := api.NewProjectHandler(repo)
		ar.Get("/projects", apiProjH.ListProjects)
		ar.Post("/projects", apiProjH.CreateProject)
		ar.Get("/project-groups", apiProjH.ListProjectGroups)
		ar.With(auth.RequireRole("admin")).
			Post("/project-groups", apiProjH.CreateProjectGroup)
		ar.With(auth.RequireRole("admin")).
			Put("/project-groups/{id}", apiProjH.UpdateProjectGroup)
		ar.With(auth.RequireRole("admin")).
			Delete("/project-groups/{id}", api.EmptyBody(apiProjH.DeleteProjectGroup))
		apiProjectTemplatesH := api.NewProjectTemplateHandler(repo)
		ar.Get("/project-templates", apiProjectTemplatesH.List)
		apiLibraryH := api.NewTemplateLibraryHandler(repo)
		ar.Get("/template-library", apiLibraryH.List)
		ar.Get("/template-library/{slug}", apiLibraryH.Preview)

		apiEnvH := api.NewEnvironmentHandler(repo)
		ar.Get("/environments", apiEnvH.ListEnvironments)
		ar.Get("/environments/{id}/deployment-windows", apiEnvH.Windows)
		ar.With(auth.RequireRole("admin")).Put(
			"/environments/{id}/deployment-windows", apiEnvH.Windows,
		)
		ar.With(auth.RequireRole("admin")).Delete(
			"/environments/{id}/deployment-windows", api.EmptyBody(apiEnvH.Windows),
		)
		ar.Post("/environments", apiEnvH.CreateEnvironment)
		ar.Get("/environments/{id}", apiEnvH.GetEnvironment)
		ar.Put("/environments/{id}", apiEnvH.UpdateEnvironment)
		ar.With(auth.RequireRole("admin")).Delete(
			"/environments/{id}",
			api.EmptyBody(apiEnvH.DeleteEnvironment),
		)

		apiLcH := api.NewLifecycleHandler(repo)
		apiLcVariablesH := api.NewLifecycleVariableHandler(repo)
		apiLifecycleCredentialsH := api.NewCredentialHandler(repo, true)
		ar.With(auth.RequireRole("admin")).
			Get("/lifecycles/{id}/credentials/candidates", apiLifecycleCredentialsH.Candidates)
		ar.With(auth.RequireRole("admin")).
			Post("/lifecycles/{id}/credentials", apiLifecycleCredentialsH.Create)
		ar.With(auth.RequireRole("admin")).
			Post("/lifecycles/{id}/credentials/enroll", apiLifecycleCredentialsH.Enroll)
		ar.With(auth.RequireRole("admin")).
			Delete("/lifecycles/{id}/credentials/{kind}/{credentialId}", apiLifecycleCredentialsH.Delete)
		ar.With(auth.RequireRole("admin")).
			Get("/lifecycles/{id}/credentials", apiLifecycleCredentialsH.List)
		ar.With(auth.RequireRole("admin")).
			Put("/lifecycles/{id}/credentials/{kind}/{credentialId}", apiLifecycleCredentialsH.Save)
		ar.With(auth.RequireRole("admin")).
			Post("/lifecycles/{id}/credentials/{kind}/{credentialId}/rotate", apiLifecycleCredentialsH.Save)
		ar.With(auth.RequireRole("admin")).
			Get("/lifecycles/{id}/variables", apiLcVariablesH.List)
		ar.With(auth.RequireRole("admin")).
			Post("/lifecycles/{id}/variables", apiLcVariablesH.Create)
		ar.With(auth.RequireRole("admin")).
			Get("/lifecycles/{id}/variables/{varId}", apiLcVariablesH.Get)
		ar.With(auth.RequireRole("admin")).
			Put("/lifecycles/{id}/variables/{varId}", apiLcVariablesH.Update)
		ar.With(auth.RequireRole("admin")).
			Delete("/lifecycles/{id}/variables/{varId}", api.EmptyBody(apiLcVariablesH.Delete))
		ar.Get("/lifecycles", apiLcH.ListLifecycles)
		ar.Post("/lifecycles", apiLcH.CreateLifecycle)
		ar.Get("/lifecycles/{id}", apiLcH.GetLifecycle)
		ar.With(auth.RequireRole("admin")).
			Delete("/lifecycles/{id}", api.EmptyBody(apiLcH.DeleteLifecycle))
		ar.Post("/lifecycles/{id}/save", apiLcH.SaveLifecycle)
		ar.With(auth.RequireRole("admin")).
			Post("/lifecycles/{id}/stages", apiLcH.AddStage)
		ar.With(auth.RequireRole("admin")).
			Post("/lifecycles/{id}/stages/reorder", apiLcH.ReorderStages)
		ar.With(auth.RequireRole("admin")).
			Patch("/lifecycles/{id}/stages/{stageId}", apiLcH.UpdateStage)
		ar.With(auth.RequireRole("admin")).Post(
			"/lifecycles/{id}/stages/{stageId}/delete",
			api.EmptyBody(apiLcH.DeleteStage),
		)

		apiTplH := api.NewStepTemplateHandler(repo)
		ar.Get("/templates", apiTplH.ListTemplates)
		ar.Post("/templates", apiTplH.CreateTemplate)
		ar.Get("/templates/{id}", apiTplH.GetTemplate)
		ar.Put("/templates/{id}", apiTplH.UpdateTemplate)
		ar.Delete("/templates/{id}", api.EmptyBody(apiTplH.DeleteTemplate))
		ar.Get("/templates/{id}/history", apiTplH.ListTemplateHistory)

		apiRelH := api.NewReleaseHandler(repo).SetRunner(rnr)
		apiDepH := api.NewDeploymentHandler(repo, rnr)
		artifactGateH := handler.NewArtifactGateHandler(repo, rnr)
		apiRunbookH := api.NewRunbookHandler(repo, rnr)
		apiSchedH := api.NewScheduleHandler(repo)
		apiLogH := api.NewLogHandler(rnr.Broker(), repo)

		// Non-scoped deployment list (filtered by query params).
		ar.Get("/deployments", apiDepH.ListDeployments)
		ar.Get("/deployments/activity", apiDepH.DeploymentActivity)

		// Deployment-scoped sub-group (deployment → release → project).
		ar.Group(func(dar chi.Router) {
			dar.Use(auth.RequireDeploymentProjectAccess(repo))

			dar.Get("/deployments/{id}", apiDepH.GetDeployment)
			dar.Get("/deployments/{id}/status", apiDepH.GetDeploymentStatus)
			dar.Get("/deployments/{id}/staging", apiDepH.ListStaging)
			dar.Get("/deployments/{id}/artifact-gates", artifactGateH.List)
			dar.Get(
				"/deployments/{id}/artifact-gates/{stepIndex}/review",
				artifactGateH.Review,
			)
			dar.Get(
				"/deployments/{id}/artifact-gates/{stepIndex}/artifact",
				artifactGateH.Download,
			)
			dar.Post(
				"/deployments/{id}/artifact-gates/{stepIndex}/approve",
				artifactGateH.Approve,
			)
			dar.Post(
				"/deployments/{id}/artifact-gates/{stepIndex}/reject",
				artifactGateH.Reject,
			)
			dar.Get("/deployments/{id}/verification", apiDepH.GetVerification)
			dar.Get("/deployments/{id}/logs", apiDepH.ListDeploymentLogs)
			dar.Get("/deployments/{id}/logs/page", apiLogH.Page)
			dar.Get("/deployments/{id}/logs/stream", apiLogH.StreamLogs)
			dar.Get("/deployments/{id}/logs.txt", apiLogH.ExportLogs)
			dar.Get("/deployments/{id}/logs/{logId}", apiLogH.GetLog)
			dar.Get("/deployments/{id}/events", apiDepH.DeploymentEvents)
			dar.Post(
				"/deployments/{id}/cancel",
				api.EmptyBody(apiDepH.CancelDeployment),
			)
			dar.Post(
				"/deployments/{id}/retry",
				api.EmptyBody(apiDepH.RetryDeployment),
			)
			dar.Post(
				"/deployments/{id}/redeploy",
				api.EmptyBody(apiDepH.RedeployDeployment),
			)
			dar.Get("/deployments/{id}/rollback", apiDepH.PreviewRollback)
			dar.Post("/deployments/{id}/rollback", apiDepH.RollbackDeployment)

			dar.Group(func(aar chi.Router) {
				aar.Use(auth.RequireRole("admin"))
				aar.Post(
					"/deployments/{id}/approve",
					api.EmptyBody(apiDepH.ApproveDeployment),
				)
				aar.Post(
					"/deployments/{id}/run-now",
					api.EmptyBody(apiDepH.RunNow),
				)
			})
		})

		ar.With(auth.RequireDeploymentStepRetryAccessNotFound(repo)).Post(
			"/deployments/{id}/steps/{stepIndex}/retry",
			apiDepH.RetryDeploymentStep,
		)
		ar.With(auth.RequireProjectAccessNotFound(repo)).Delete(
			"/projects/{id}/runbooks/{runbookId}", api.EmptyBody(apiRunbookH.Delete),
		)

		// Project-scoped sub-group.
		ar.Group(func(par chi.Router) {
			par.Use(auth.RequireProjectAccess(repo))
			par.Get(
				"/projects/{id}/environments/{envId}/deployment-windows",
				apiEnvH.Windows,
			)
			par.Put(
				"/projects/{id}/environments/{envId}/deployment-windows",
				apiEnvH.Windows,
			)
			par.Delete(
				"/projects/{id}/environments/{envId}/deployment-windows",
				api.EmptyBody(apiEnvH.Windows),
			)
			par.Get(
				"/execute-grants/projects/{id}/releases",
				tokensH.ListExecuteProjectReleases,
			)
			par.Get(
				"/execute-grants/projects/{id}/runbooks",
				tokensH.ListExecuteProjectRunbooks,
			)
			par.Get(
				"/projects/{id}/template-library",
				apiLibraryH.ListForProject,
			)
			par.Get(
				"/projects/{id}/template-library/{slug}",
				apiLibraryH.PreviewForProject,
			)
			par.Post(
				"/projects/{id}/template-library/{slug}/apply",
				apiLibraryH.Apply,
			)
			par.Get(
				"/projects/{id}/project-templates",
				apiProjectTemplatesH.ListForProject,
			)
			par.Post(
				"/projects/{id}/project-templates",
				apiProjectTemplatesH.Save,
			)
			par.Get(
				"/projects/{id}/project-templates/{templateId}",
				apiProjectTemplatesH.Preview,
			)
			par.Post(
				"/projects/{id}/project-templates/{templateId}/projects",
				apiProjectTemplatesH.Apply,
			)

			par.Get("/projects/{id}", apiProjH.GetProject)
			par.Put("/projects/{id}/group", apiProjH.MoveProjectGroup)
			par.Put("/projects/{id}", apiProjH.UpdateProject)
			par.Delete("/projects/{id}", api.EmptyBody(apiProjH.DeleteProject))
			par.Get(
				"/projects/{id}/notifications",
				apiProjH.GetProjectNotifications,
			)
			par.Put(
				"/projects/{id}/notifications",
				apiProjH.UpdateProjectNotifications,
			)

			apiStepH := api.NewStepHandler(repo)
			par.Post("/projects/{id}/ansible/preview", apiStepH.PreviewAnsible)
			par.Get("/projects/{id}/steps/git-export", apiStepH.ExportGitSteps)
			par.Post(
				"/projects/{id}/steps/git-export/push",
				apiStepH.PushGitSteps,
			)
			par.Get(
				"/projects/{id}/steps/git-preview",
				apiStepH.PreviewGitSteps,
			)
			par.Get(
				"/projects/{id}/steps/git-source",
				apiStepH.GetGitStepSource,
			)
			par.Put(
				"/projects/{id}/steps/git-source",
				apiStepH.SetGitStepSource,
			)
			par.Delete(
				"/projects/{id}/steps/git-source",
				api.EmptyBody(apiStepH.RemoveGitStepSource),
			)
			par.Post(
				"/projects/{id}/steps/git-check",
				api.EmptyBody(apiStepH.CheckGitStepSource),
			)
			par.Post("/projects/{id}/steps/git-import", apiStepH.ImportGitSteps)
			par.Get("/projects/{id}/steps", apiStepH.ListSteps)
			par.Post("/projects/{id}/steps", apiStepH.CreateStep)
			par.Get("/projects/{id}/steps/{stepId}", apiStepH.GetStep)
			par.Put("/projects/{id}/steps/{stepId}", apiStepH.UpdateStep)
			par.Delete(
				"/projects/{id}/steps/{stepId}",
				api.EmptyBody(apiStepH.DeleteStep),
			)
			par.Patch("/projects/{id}/steps/reorder", apiStepH.ReorderSteps)

			apiVarH := api.NewVariableHandler(repo)
			artifactH := api.NewArtifactHandler(repo)
			argoH := api.NewArgoHandler(repo, rnr)
			par.Get(
				"/projects/{id}/argocd/application",
				argoH.PackageApplication,
			)
			par.Put(
				"/projects/{id}/argocd/application",
				argoH.SavePackageApplication,
			)
			par.Post(
				"/projects/{id}/argocd/application-plan",
				argoH.PreparePackage,
			)
			par.Get("/projects/{id}/argocd", argoH.Dashboard)
			par.Get("/projects/{id}/argocd/instances", argoH.InstanceTargets)
			par.Get("/projects/{id}/argocd/resources", argoH.Component)
			par.Get(
				"/projects/{id}/argocd/resources/manifest",
				argoH.Manifest,
			)
			par.Get(
				"/projects/{id}/argocd/deployments/{resourceName}",
				argoH.Workload,
			)
			par.Get("/projects/{id}/argocd/connection", argoH.Connection)
			par.Put("/projects/{id}/argocd/connection", argoH.Save)
			par.Delete(
				"/projects/{id}/argocd/connection",
				api.EmptyBody(argoH.Delete),
			)
			par.Post("/projects/{id}/argocd/applications", argoH.Discover)
			par.Get("/projects/{id}/argocd/sync-plan", argoH.Plan)
			par.Post("/projects/{id}/argocd/sync", argoH.Sync)
			par.Get("/projects/{id}/argocd/syncs/{syncId}", argoH.Record)
			apiCredentialsH := api.NewCredentialHandler(repo, false)
			par.Get("/projects/{id}/credentials/status", apiCredentialsH.Status)
			par.Get(
				"/projects/{id}/credentials/candidates",
				apiCredentialsH.Candidates,
			)
			par.Post("/projects/{id}/credentials", apiCredentialsH.Create)
			par.Post(
				"/projects/{id}/credentials/enroll",
				apiCredentialsH.Enroll,
			)
			par.Delete(
				"/projects/{id}/credentials/{kind}/{credentialId}",
				apiCredentialsH.Delete,
			)
			par.Get("/projects/{id}/credentials", apiCredentialsH.List)
			par.Put(
				"/projects/{id}/credentials/{kind}/{credentialId}",
				apiCredentialsH.Save,
			)
			par.Post(
				"/projects/{id}/credentials/{kind}/{credentialId}/rotate",
				apiCredentialsH.Save,
			)
			par.Get("/projects/{id}/package-repository", artifactH.Get)
			par.Put("/projects/{id}/package-repository", artifactH.Save)
			par.Delete(
				"/projects/{id}/package-repository",
				api.EmptyBody(artifactH.Delete),
			)
			par.Post("/projects/{id}/package-repository/test", artifactH.Test)
			par.Get(
				"/projects/{id}/releases/{relId}/artifact",
				artifactH.ReleasePin,
			)
			par.Get("/projects/{id}/variables", apiVarH.ListVariables)
			par.Get("/projects/{id}/variables/available", apiVarH.Available)
			par.Get(
				"/projects/{id}/variables/inherited",
				apiLcVariablesH.Inherited,
			)
			par.Post("/projects/{id}/variables", apiVarH.CreateVariable)
			par.Get("/projects/{id}/variables/{varId}", apiVarH.GetVariable)
			par.Put("/projects/{id}/variables/{varId}", apiVarH.UpdateVariable)
			par.Put(
				"/projects/{id}/variables/{varId}/group",
				apiVarH.UpdateVariableGroup,
			)
			par.Delete(
				"/projects/{id}/variables/{varId}",
				api.EmptyBody(apiVarH.DeleteVariable),
			)

			par.Get("/projects/{id}/templates-picker", apiTplH.TemplatesPicker)

			apiMemberH := api.NewMemberHandler(repo)
			par.Get("/projects/{id}/members", apiMemberH.ListMembers)
			par.Post("/projects/{id}/members", apiMemberH.AddMember)
			par.Delete(
				"/projects/{id}/members/{userId}",
				api.EmptyBody(apiMemberH.RemoveMember),
			)
			par.Put(
				"/projects/{id}/members/{userId}",
				apiMemberH.UpdateMemberRole,
			)

			apiProjectAGH := api.NewAccessGroupHandler(repo)
			par.Get(
				"/projects/{id}/access-groups",
				apiProjectAGH.ListProjectGroups,
			)
			par.Post(
				"/projects/{id}/access-groups",
				apiProjectAGH.AssignProjectGroup,
			)
			par.Put(
				"/projects/{id}/access-groups/{groupId}",
				apiProjectAGH.UpdateProjectGroupRole,
			)
			par.Delete(
				"/projects/{id}/access-groups/{groupId}",
				api.EmptyBody(apiProjectAGH.RemoveProjectGroup),
			)
			par.Get(
				"/projects/{id}/effective-members",
				apiProjectAGH.ListEffectiveMembers,
			)

			par.Get("/projects/{id}/releases", apiRelH.ListReleases)
			par.Post("/projects/{id}/releases", apiRelH.CreateRelease)
			par.Get("/projects/{id}/releases/{relId}", apiRelH.GetRelease)
			par.Get(
				"/projects/{id}/releases/{relId}/deployment-targets",
				apiRelH.DeploymentTargets,
			)
			par.Delete(
				"/projects/{id}/releases/{relId}",
				api.EmptyBody(apiRelH.DeleteRelease),
			)
			par.Post(
				"/projects/{id}/releases/{relId}/refresh",
				api.EmptyBody(apiRelH.RefreshRelease),
			)

			par.Post("/projects/{id}/deployments", apiDepH.CreateDeployment)
			par.Get("/projects/{id}/deployments", apiDepH.ListDeployments)
			par.Get(
				"/projects/{id}/execution-history",
				apiDepH.ExecutionHistory,
			)
			apiRolloutH := api.NewRolloutHandler(repo, rnr)
			par.Post("/projects/{id}/rollouts", apiRolloutH.CreateRollout)
			par.Get("/projects/{id}/rollouts", apiRolloutH.ListRollouts)
			par.Get(
				"/projects/{id}/rollouts/{rolloutId}",
				apiRolloutH.GetRollout,
			)
			par.Post(
				"/projects/{id}/rollouts/{rolloutId}/pause",
				api.EmptyBody(apiRolloutH.PauseRollout),
			)
			par.Post(
				"/projects/{id}/rollouts/{rolloutId}/resume",
				api.EmptyBody(apiRolloutH.ResumeRollout),
			)
			par.Post(
				"/projects/{id}/rollouts/{rolloutId}/redeploy",
				api.EmptyBody(apiRolloutH.RedeployRollout),
			)
			par.Post(
				"/projects/{id}/rollouts/{rolloutId}/cancel",
				api.EmptyBody(apiRolloutH.CancelRollout),
			)
			par.Post(
				"/projects/{id}/runbooks/{runbookId}/schedules/{scheduleId}/resume",
				api.EmptyBody(apiRunbookH.ResumeSchedule),
			)
			par.Post(
				"/projects/{id}/runbooks/{runbookId}/schedules/{scheduleId}/pause",
				api.EmptyBody(apiRunbookH.PauseSchedule),
			)
			par.Get(
				"/projects/{id}/runbooks/git-preview",
				apiStepH.PreviewGitRunbooks,
			)
			par.Post(
				"/projects/{id}/runbooks/git-import",
				apiStepH.ImportGitRunbooks,
			)
			par.Post(
				"/projects/{id}/runbooks/git-export/push",
				apiStepH.PushGitRunbooks,
			)
			par.Get(
				"/projects/{id}/runbooks/git-export",
				apiStepH.ExportGitRunbooks,
			)
			par.Get("/projects/{id}/runbooks", apiRunbookH.List)
			par.Post("/projects/{id}/runbooks", apiRunbookH.Create)
			par.Get("/projects/{id}/runbooks/{runbookId}", apiRunbookH.Get)
			par.Put("/projects/{id}/runbooks/{runbookId}", apiRunbookH.Save)
			par.Get(
				"/projects/{id}/runbooks/{runbookId}/versions/{versionId}",
				apiRunbookH.Version,
			)
			par.Post(
				"/projects/{id}/runbooks/{runbookId}/executions",
				apiRunbookH.Execute,
			)
			par.Get(
				"/projects/{id}/runbooks/{runbookId}/schedules",
				apiRunbookH.ListSchedules,
			)
			par.Post(
				"/projects/{id}/runbooks/{runbookId}/schedules",
				apiRunbookH.CreateSchedule,
			)
			par.Post(
				"/projects/{id}/runbooks/{runbookId}/schedules/{scheduleId}/disable",
				api.EmptyBody(apiRunbookH.DisableSchedule),
			)
			par.Get(
				"/projects/{id}/runbook-executions",
				apiRunbookH.ListExecutions,
			)
			par.Get(
				"/projects/{id}/runbook-executions/{executionId}",
				apiRunbookH.GetExecution,
			)
			par.Get(
				"/projects/{id}/runbook-executions/{executionId}/logs",
				apiRunbookH.Logs,
			)
			par.Get(
				"/projects/{id}/runbook-executions/{executionId}/logs/page",
				apiRunbookH.LogPage,
			)
			par.Get(
				"/projects/{id}/runbook-executions/{executionId}/logs.txt",
				apiRunbookH.ExportLogs,
			)
			par.Get(
				"/projects/{id}/runbook-executions/{executionId}/logs/stream",
				apiRunbookH.StreamLogs,
			)
			par.Post(
				"/projects/{id}/runbook-executions/{executionId}/cancel",
				api.EmptyBody(apiRunbookH.Cancel),
			)
			par.Post(
				"/projects/{id}/runbook-executions/{executionId}/retry",
				api.EmptyBody(apiRunbookH.Retry),
			)
			par.With(auth.RequireRole("admin")).Post(
				"/projects/{id}/runbook-executions/{executionId}/approve", api.EmptyBody(apiRunbookH.Approve),
			)

			par.Get("/projects/{id}/schedules", apiSchedH.ListSchedules)
			par.Post("/projects/{id}/schedules", apiSchedH.CreateSchedule)
			par.Get("/projects/{id}/schedules/{schedId}", apiSchedH.GetSchedule)
			par.Put(
				"/projects/{id}/schedules/{schedId}",
				apiSchedH.UpdateSchedule,
			)
			par.Delete(
				"/projects/{id}/schedules/{schedId}",
				api.EmptyBody(apiSchedH.DeleteSchedule),
			)
			par.Post(
				"/projects/{id}/schedules/{schedId}/toggle",
				api.EmptyBody(apiSchedH.ToggleSchedule),
			)
		})

		// /users/me is the only user route that's open to every
		// authenticated caller (it returns the bearer token's own
		// user). The rest of /users/* lives on the admin sub-group
		// above so non-admins can neither read, write, nor delete
		// other users.
		apiUserH := api.NewUserHandler(repo)
		ar.Get("/users/me", apiUserH.GetCurrentUser)
		ar.Get("/users/me/preferences", apiUserH.GetCurrentUserPreferences)
		ar.Put("/users/me/preferences", apiUserH.UpdateCurrentUserPreferences)
		ar.Post("/users/me/password", authHandler.SecurityPasswordAPI)
	})

	swaggerH := api.NewSwaggerHandler()
	r.Get("/api/swagger/spec", swaggerH.Spec)
	r.With(auth.OptionalAuthMiddleware(repo)).
		Get("/api/swagger/index.html", swaggerH.UI)
	r.Get("/api/swagger", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/api/swagger/index.html", http.StatusFound)
	})
	r.With(auth.OptionalAuthMiddleware(repo)).
		Get("/api/swagger/", swaggerH.UI)

	return r
}
