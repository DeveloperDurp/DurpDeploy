package pages

import (
	"bytes"
	"context"
	"database/sql"
	"strings"
	"testing"

	"durpdeploy/internal/buildinfo"
	"durpdeploy/internal/db"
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
		static.URL("icons/mascot-hero.png"),
	} {
		if !strings.Contains(html, want) {
			t.Errorf("rendered login page missing %q", want)
		}
	}
	if strings.Contains(html, "navbar-logo-blue") {
		t.Error("old inline DD SVG logo should be removed")
	}
}

func mainSection(t *testing.T, html string) string {
	t.Helper()
	_, after, ok := strings.Cut(html, "<main")
	if !ok {
		t.Fatal("rendered HTML missing <main>")
	}
	return after
}

func TestLoginMFAAndVersionUseBrandMark(t *testing.T) {
	mfaHTML := renderHTML(
		t,
		func(ctx context.Context, buf *bytes.Buffer) error {
			return LoginMFAPage(
				"/login/mfa",
				"csrf",
				LoginMFAAvailability{TOTP: true},
				"",
			).Render(ctx, buf)
		},
	)
	if !strings.Contains(
		mainSection(t, mfaHTML),
		static.URL("icons/brand-mark.png"),
	) {
		t.Error("MFA page main content missing brand mark")
	}

	verHTML := renderHTML(
		t,
		func(ctx context.Context, buf *bytes.Buffer) error {
			return VersionPage(
				buildinfo.Info{Version: "v1.0.0"},
				"/settings/version",
			).Render(ctx, buf)
		},
	)
	if !strings.Contains(
		mainSection(t, verHTML),
		static.URL("icons/brand-mark.png"),
	) {
		t.Error("version page main content missing brand mark")
	}
}

func TestErrorPageUsesContextualMascots(t *testing.T) {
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
}

func TestDashboardDocsAndEmptyStatesUseMascots(t *testing.T) {
	homeHTML := renderHTML(
		t,
		func(ctx context.Context, buf *bytes.Buffer) error {
			return IndexPage("/", HomeDeploymentsView{}).Render(ctx, buf)
		},
	)
	if !strings.Contains(homeHTML, static.URL("icons/mascot-hero.png")) {
		t.Error("all-clear dashboard missing hero mascot")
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
			asset: "icons/mascot-docs.png",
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

func TestDeploymentStatusMascotAndArtifactApproval(t *testing.T) {
	statusCases := []struct {
		status string
		asset  string
		hidden bool
	}{
		{"succeeded", "icons/mascot-rocket.png", false},
		{"pending_approval", "icons/mascot-approval.png", false},
		{"failed", "icons/mascot-error.png", false},
		{"rejected", "icons/mascot-error.png", false},
		{"expired", "icons/mascot-error.png", false},
		{"cleanup_unconfirmed", "icons/mascot-error.png", false},
		{"running", "", true},
	}
	for _, tc := range statusCases {
		t.Run(tc.status, func(t *testing.T) {
			html := renderHTML(
				t,
				func(ctx context.Context, buf *bytes.Buffer) error {
					return DeploymentStatusMascot(
						db.Deployment{Status: tc.status},
						false,
					).Render(ctx, buf)
				},
			)
			if tc.hidden {
				if !strings.Contains(html, `class="hidden"`) {
					t.Errorf("expected hidden container for %s", tc.status)
				}
				return
			}
			if !strings.Contains(html, static.URL(tc.asset)) {
				t.Errorf("status %s missing %q", tc.status, tc.asset)
			}
		})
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
}
