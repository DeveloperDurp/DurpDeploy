package pages

import (
	"bytes"
	"context"
	"database/sql"
	"net/http/httptest"
	"strings"
	"testing"

	"durpdeploy/internal/agentserver"
	"durpdeploy/internal/auth"
	"durpdeploy/internal/buildinfo"
	"durpdeploy/internal/db"
	"durpdeploy/internal/repository"
	"durpdeploy/static"
)

func renderHTML(
	t *testing.T,
	fn func(context.Context, *bytes.Buffer) error,
) string {
	t.Helper()
	var buf bytes.Buffer
	if err := fn(context.Background(), &buf); err != nil {
		t.Fatalf("render error: %v", err)
	}
	return buf.String()
}

func renderHTMLWithContext(
	t *testing.T,
	ctx context.Context,
	fn func(context.Context, *bytes.Buffer) error,
) string {
	t.Helper()
	var buf bytes.Buffer
	if err := fn(ctx, &buf); err != nil {
		t.Fatalf("render error: %v", err)
	}
	return buf.String()
}

func mainSection(t *testing.T, html string) string {
	t.Helper()
	_, after, ok := strings.Cut(html, "<main")
	if !ok {
		t.Fatal("rendered HTML missing <main>")
	}
	return after
}

func TestBaseLayoutIncludesMascotBrandMarkAndFavicons(t *testing.T) {
	html := renderHTML(t, func(ctx context.Context, buf *bytes.Buffer) error {
		return LoginPage("/login", "", "", "").Render(ctx, buf)
	})

	firstIcon := `<link rel="icon" type="image/png" sizes="64x64" ` +
		`href="/static/icons/favicon-64.png">`
	if !strings.Contains(html, firstIcon) {
		t.Fatalf("missing primary favicon-64 link:\n%s", html)
	}
	for _, want := range []string{
		static.URL("icons/favicon-32.png"),
		static.URL("icons/favicon.ico"),
		static.URL("icons/apple-touch-icon.png"),
		static.URL("icons/brand-mark.png"),
	} {
		if !strings.Contains(html, want) {
			t.Errorf("rendered login page missing %q", want)
		}
	}
	if !strings.Contains(
		mainSection(t, html),
		static.URL("icons/mascot-locked.png"),
	) {
		t.Error("login page main content missing locked mascot")
	}
	if strings.Contains(html, "navbar-logo-blue") {
		t.Error("old inline DD SVG logo should be removed")
	}
}

func TestHeaderPagesAvoidDuplicateHeaderIcons(t *testing.T) {
	adminCtx := auth.SetUser(
		httptest.NewRequest("GET", "/", nil),
		&db.User{ID: 1, Role: "admin"},
	).Context()

	cases := []struct {
		name   string
		render func(context.Context, *bytes.Buffer) error
	}{
		{
			name: "login MFA",
			render: func(ctx context.Context, buf *bytes.Buffer) error {
				return LoginMFAPage(
					"/login/mfa",
					"csrf",
					LoginMFAAvailability{TOTP: true},
					"",
				).Render(ctx, buf)
			},
		},
		{
			name: "version",
			render: func(ctx context.Context, buf *bytes.Buffer) error {
				return VersionPage(
					buildinfo.Info{Version: "v1.0.0"},
					"/settings/version",
				).Render(ctx, buf)
			},
		},
		{
			name: "security",
			render: func(ctx context.Context, buf *bytes.Buffer) error {
				return SecurityPage(
					nil,
					false,
					false,
					0,
					true,
					"",
					false,
					"/settings/security",
				).Render(ctx, buf)
			},
		},
		{
			name: "deploy form",
			render: func(ctx context.Context, buf *bytes.Buffer) error {
				return DeployFormPage(
					db.Project{ID: 1, Name: "Web"},
					nil,
					nil,
					nil,
					"/projects/1/deploy",
					false,
				).Render(ctx, buf)
			},
		},
		{
			name: "populated agents list",
			render: func(ctx context.Context, buf *bytes.Buffer) error {
				return AgentsPage(
					[]db.Agent{{ID: "a1", Name: "Runner", Status: "active"}},
					nil,
					nil,
					"",
					"/admin/agents",
				).Render(ctx, buf)
			},
		},
		{
			name: "agent pairing confirmation",
			render: func(ctx context.Context, buf *bytes.Buffer) error {
				return AgentPairingConfirmationPage(
					agentserver.PairingChallenge{ID: "c1", Name: "Runner"},
					"/admin/agents/pair/c1",
				).Render(ctx, buf)
			},
		},
		{
			name: "online agent detail",
			render: func(ctx context.Context, buf *bytes.Buffer) error {
				return AgentDetailPage(
					db.Agent{ID: "a1", Name: "Runner", Status: "active"},
					nil,
					nil,
					nil,
					nil,
					repository.AgentHealthReport{
						AdministrativeStatus: "active",
						Health:               "online",
					},
					"/admin/agents/a1",
				).Render(ctx, buf)
			},
		},
		{
			name: "rollback confirmation",
			render: func(ctx context.Context, buf *bytes.Buffer) error {
				return RollbackConfirmation(
					repository.RollbackPreview{
						SourceDeploymentID: 2,
						TargetDeploymentID: 1,
						EnvironmentName:    "Prod",
						SourceVersion:      "v2",
						TargetVersion:      "v1",
					},
					"/deployments/2/rollback",
				).Render(ctx, buf)
			},
		},
		{
			name: "rollback unavailable",
			render: func(ctx context.Context, buf *bytes.Buffer) error {
				return RollbackUnavailable(
					2,
					"No prior successful deployment exists.",
					"/deployments/2/rollback",
				).Render(ctx, buf)
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			html := renderHTMLWithContext(t, adminCtx, tc.render)
			if !strings.Contains(html, static.URL("icons/brand-mark.png")) {
				t.Errorf("%s page missing navbar brand mark", tc.name)
			}
			if strings.Contains(mainSection(t, html), "/static/icons/") {
				t.Errorf(
					"%s main content should not repeat header icon",
					tc.name,
				)
			}
		})
	}
}

func TestErrorAndForbiddenPagesUseContextualMascots(t *testing.T) {
	notFoundHTML := renderHTML(
		t,
		func(ctx context.Context, buf *bytes.Buffer) error {
			return ErrorPage(
				"Not Found",
				"The page you are looking for does not exist.",
				"/missing",
			).Render(ctx, buf)
		},
	)
	if !strings.Contains(notFoundHTML, static.URL("icons/mascot-404.png")) {
		t.Error("404 page missing 404 mascot")
	}

	serverErrHTML := renderHTML(
		t,
		func(ctx context.Context, buf *bytes.Buffer) error {
			return ErrorPage(
				"Internal Server Error",
				"Something went wrong.",
				"/boom",
			).Render(ctx, buf)
		},
	)
	if !strings.Contains(serverErrHTML, static.URL("icons/mascot-error.png")) {
		t.Error("500 page missing error mascot")
	}

	forbiddenHTML := renderHTML(
		t,
		func(ctx context.Context, buf *bytes.Buffer) error {
			return ViewerForbiddenMessage(
				"New Project",
				"create",
				"a project",
				"/projects",
				"/projects/new",
			).Render(ctx, buf)
		},
	)
	if !strings.Contains(
		mainSection(t, forbiddenHTML),
		static.URL("icons/mascot-locked.png"),
	) {
		t.Error("403 forbidden page missing locked mascot")
	}
}

func TestDashboardDocsSecurityAndEmptyStatesUseMascots(t *testing.T) {
	homeHTML := renderHTML(
		t,
		func(ctx context.Context, buf *bytes.Buffer) error {
			return IndexPage("/", HomeDeploymentsView{}).Render(ctx, buf)
		},
	)
	if !strings.Contains(
		mainSection(t, homeHTML),
		static.URL("icons/mascot-sleeping.png"),
	) {
		t.Error("all-clear dashboard missing sleeping mascot")
	}

	docsHTML := renderHTML(
		t,
		func(ctx context.Context, buf *bytes.Buffer) error {
			return Documentation().Render(ctx, buf)
		},
	)
	if !strings.Contains(docsHTML, static.URL("icons/mascot-docs.png")) {
		t.Error("documentation page missing docs mascot")
	}

	maintHTML := renderHTML(
		t,
		func(ctx context.Context, buf *bytes.Buffer) error {
			return AdminMaintenancePage(
				nil,
				nil,
				"",
				"",
				"/admin/maintenance",
			).Render(ctx, buf)
		},
	)
	if !strings.Contains(
		mainSection(t, maintHTML),
		static.URL("icons/mascot-sleeping.png"),
	) {
		t.Error("idle queue maintenance page missing sleeping mascot")
	}

	credsHTML := renderHTML(
		t,
		func(ctx context.Context, buf *bytes.Buffer) error {
			return CredentialsPage(
				CredentialsData{OwnerID: 1, Name: "Web"},
				"/projects/1/credentials",
			).Render(ctx, buf)
		},
	)
	if !strings.Contains(
		mainSection(t, credsHTML),
		static.URL("icons/mascot-locked.png"),
	) {
		t.Error("empty credentials page missing locked mascot")
	}

	emptyCases := []struct {
		name   string
		asset  string
		render func(context.Context, *bytes.Buffer) error
	}{
		{
			name:  "projects empty",
			asset: "icons/mascot-docs.png",
			render: func(ctx context.Context, buf *bytes.Buffer) error {
				return ProjectsList(nil, nil, ProjectListState{}).
					Render(ctx, buf)
			},
		},
		{
			name:  "environments empty",
			asset: "icons/mascot-docs.png",
			render: func(ctx context.Context, buf *bytes.Buffer) error {
				return EnvironmentsListFragment(nil).Render(ctx, buf)
			},
		},
		{
			name:  "lifecycles empty",
			asset: "icons/mascot-docs.png",
			render: func(ctx context.Context, buf *bytes.Buffer) error {
				return LifecyclesListFragment(nil).Render(ctx, buf)
			},
		},
		{
			name:  "templates empty",
			asset: "icons/mascot-docs.png",
			render: func(ctx context.Context, buf *bytes.Buffer) error {
				return TemplatesListFragment(nil).Render(ctx, buf)
			},
		},
		{
			name:  "deployments empty",
			asset: "icons/mascot-sleeping.png",
			render: func(ctx context.Context, buf *bytes.Buffer) error {
				return DeploymentsList(DeploymentsView{}, false).
					Render(ctx, buf)
			},
		},
		{
			name:  "deployments filtered empty",
			asset: "icons/mascot-404.png",
			render: func(ctx context.Context, buf *bytes.Buffer) error {
				view := DeploymentsView{
					FilterStatus: sql.NullString{
						String: "failed",
						Valid:  true,
					},
				}
				return DeploymentsList(view, false).Render(ctx, buf)
			},
		},
	}

	for _, tc := range emptyCases {
		t.Run(tc.name, func(t *testing.T) {
			html := renderHTML(t, tc.render)
			if !strings.Contains(html, static.URL(tc.asset)) {
				t.Errorf("%s missing %q", tc.name, tc.asset)
			}
		})
	}
}

func TestDeploymentRollbackAndAgentMascots(t *testing.T) {
	statusCases := []struct {
		name             string
		status           string
		waitingForAgents bool
		asset            string
		hidden           bool
	}{
		{"running", "running", false, "icons/mascot-deploying.png", false},
		{
			"publishing_artifact",
			"publishing_artifact",
			false,
			"icons/mascot-deploying.png",
			false,
		},
		{
			"waiting_for_agents",
			"running",
			true,
			"icons/mascot-offline.png",
			false,
		},
		{"succeeded", "succeeded", false, "icons/mascot-rocket.png", false},
		{
			"pending_approval",
			"pending_approval",
			false,
			"icons/mascot-approval.png",
			false,
		},
		{"cancelled", "cancelled", false, "icons/mascot-rollback.png", false},
		{"failed", "failed", false, "icons/mascot-error.png", false},
		{"rejected", "rejected", false, "icons/mascot-error.png", false},
		{"expired", "expired", false, "icons/mascot-error.png", false},
		{
			"cleanup_unconfirmed",
			"cleanup_unconfirmed",
			false,
			"icons/mascot-error.png",
			false,
		},
		{"queued", "queued", false, "", true},
		{
			"terminal_ignores_waiting",
			"succeeded",
			true,
			"icons/mascot-rocket.png",
			false,
		},
	}
	for _, tc := range statusCases {
		t.Run(tc.name, func(t *testing.T) {
			html := renderHTML(
				t,
				func(ctx context.Context, buf *bytes.Buffer) error {
					return DeploymentStatusMascot(
						db.Deployment{Status: tc.status},
						tc.waitingForAgents,
						false,
					).Render(ctx, buf)
				},
			)
			if tc.hidden {
				if !strings.Contains(html, `class="hidden"`) {
					t.Errorf("expected hidden container for %s", tc.name)
				}
				return
			}
			if !strings.Contains(html, static.URL(tc.asset)) {
				t.Errorf("%s missing %q", tc.name, tc.asset)
			}
		})
	}

	oobHTML := renderHTML(
		t,
		func(ctx context.Context, buf *bytes.Buffer) error {
			return DeploymentStatusUpdate(
				db.Deployment{ID: 1, Status: "running"},
				true,
				0,
			).Render(ctx, buf)
		},
	)
	oobTag := `<div id="deployment-status-mascot" ` +
		`data-deployment-mascot="running" hx-swap-oob="outerHTML">`
	for _, want := range []string{
		oobTag,
		static.URL("icons/mascot-offline.png"),
		"Waiting for an agent to claim this work.",
	} {
		if !strings.Contains(oobHTML, want) {
			t.Errorf("OOB waiting status update missing %q", want)
		}
	}
	if strings.Count(oobHTML, `id="deployment-status-mascot"`) != 1 {
		t.Error("expected exactly one mascot container in OOB update")
	}

	gateHTML := renderHTML(
		t,
		func(ctx context.Context, buf *bytes.Buffer) error {
			return ArtifactGates([]ArtifactGateInfo{{
				DeploymentID: 1,
				StepIndex:    0,
				Status:       "awaiting",
			}}).Render(ctx, buf)
		},
	)
	if !strings.Contains(gateHTML, static.URL("icons/mascot-approval.png")) {
		t.Error("awaiting artifact gate missing approval mascot")
	}

	adminCtx := auth.SetUser(
		httptest.NewRequest("GET", "/", nil),
		&db.User{ID: 1, Email: "a@b.c", Name: "Admin", Role: "admin"},
	).Context()

	agentsHTML := renderHTMLWithContext(
		t,
		adminCtx,
		func(ctx context.Context, buf *bytes.Buffer) error {
			return AgentsPage(nil, nil, nil, "", "/admin/agents").
				Render(ctx, buf)
		},
	)
	agentsMain := mainSection(t, agentsHTML)
	if count := strings.Count(
		agentsMain,
		static.URL("icons/agent-mark.png"),
	); count != 1 {
		t.Errorf("empty agents list agent mark count = %d, want 1", count)
	}

	offlineAgentHTML := renderHTMLWithContext(
		t,
		adminCtx,
		func(ctx context.Context, buf *bytes.Buffer) error {
			return AgentDetailPage(
				db.Agent{ID: "a1", Name: "Runner", Status: "active"},
				nil,
				nil,
				nil,
				nil,
				repository.AgentHealthReport{
					AdministrativeStatus: "active",
					Health:               "offline",
				},
				"/admin/agents/a1",
			).Render(ctx, buf)
		},
	)
	offlineMain := mainSection(t, offlineAgentHTML)
	if strings.Contains(offlineMain, static.URL("icons/agent-mark.png")) {
		t.Error("offline agent detail should not show duplicate header icon")
	}
	if !strings.Contains(offlineMain, static.URL("icons/mascot-offline.png")) {
		t.Error("offline agent detail missing offline mascot")
	}
}
