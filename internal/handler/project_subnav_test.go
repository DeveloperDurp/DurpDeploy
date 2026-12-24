package handler_test

import (
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"

	"durpdeploy/internal/db"
)

func TestProjectSubNav_PersistsAcrossPagesAndPreservesReleaseContext(
	t *testing.T,
) {
	h := newProjectHarness(t)
	env := h.makeEnv("Dev")
	lc := h.makeLifecycle("SubNav Lifecycle", env.ID)
	proj := h.makeProject("SubNav Project")
	h.assignLifecycle(proj.ID, lc.ID)
	rel, err := h.repo.Queries.CreateRelease(
		t.Context(),
		db.CreateReleaseParams{
			ProjectID: proj.ID,
			Version:   "1.2.3",
			StepsJson: "[]",
		},
	)
	if err != nil {
		t.Fatal(err)
	}

	viewerSess := seedSession(t, h.repo, h.server.URL, "maintainer")
	if err := h.repo.Queries.AddProjectMember(
		t.Context(),
		db.AddProjectMemberParams{
			ProjectID: proj.ID,
			UserID:    viewerSess.user.ID,
			Role:      "viewer",
		},
	); err != nil {
		t.Fatal(err)
	}

	get := func(client *http.Client, target string) string {
		t.Helper()
		resp, err := client.Get(h.server.URL + target)
		if err != nil {
			t.Fatalf("GET %s: %v", target, err)
		}
		defer resp.Body.Close()
		body, err := io.ReadAll(resp.Body)
		if err != nil {
			t.Fatalf("read %s: %v", target, err)
		}
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("GET %s: got %d, want 200", target, resp.StatusCode)
		}
		return string(body)
	}

	base := fmt.Sprintf("/projects/%d", proj.ID)
	rolloutWithRel := fmt.Sprintf("%s/rollouts?release_id=%d", base, rel.ID)
	for _, tc := range [][3]string{
		{fmt.Sprintf("%s?release_id=%d", base, rel.ID), base, rolloutWithRel},
		{fmt.Sprintf("%s/releases/%d", base, rel.ID), base + "/releases", rolloutWithRel},
		{rolloutWithRel, rolloutWithRel, rolloutWithRel},
		{base + "/releases", base + "/releases", ""},
		{base + "/steps-page", base + "/steps-page", ""},
		{base + "/variables", base + "/variables", ""},
		{base + "/deployments", base + "/deployments", ""},
		{base + "/credentials", base + "/credentials", ""},
		{base + "/package-repository", base + "/package-repository", ""},
		{base + "/argocd", base + "/argocd", ""},
		{base + "/runbooks", base + "/runbooks", ""},
		{base + "/schedules", base + "/schedules", ""},
		{base + "/notifications", base + "/notifications", ""},
		{
			fmt.Sprintf("%s/deploy?release_id=%d", base, rel.ID),
			base + "/deployments",
			rolloutWithRel,
		},
		{base + "/template-library", base + "/steps-page", ""},
		{base + "/project-templates", base + "/project-templates/new", ""},
		{base + "/project-templates/new", base + "/project-templates/new", ""},
		{base + "/edit", base + "/edit", ""},
	} {
		body := get(h.authedClient(), tc[0])
		if !strings.Contains(body, `data-project-subnav`) ||
			strings.Contains(body, `project-menu-dialog`) ||
			!strings.Contains(body, fmt.Sprintf(`href="%s"`, tc[1])) ||
			!strings.Contains(body, `aria-current="page"`) {
			t.Errorf("%s: invalid project subnav active=%s", tc[0], tc[1])
		}
		if tc[2] != "" &&
			!strings.Contains(body, fmt.Sprintf(`href="%s"`, tc[2])) {
			t.Errorf("%s: missing release_id rollout link %s", tc[0], tc[2])
		}
	}

	// Global list pages must not render project subnav.
	for _, globalPath := range []string{
		"/deployments",
		fmt.Sprintf("/deployments?project_id=%d", proj.ID),
		"/templates?type=projects",
		"/templates?type=library",
	} {
		if strings.Contains(
			get(h.authedClient(), globalPath),
			`data-project-subnav`,
		) {
			t.Fatalf("%s unexpectedly rendered project subnav", globalPath)
		}
	}

	// Project deployments page hides the project selector, highlights Projects
	// in the top nav, shows the empty state, and resists ?project_id tampering.
	other := h.makeProject("Other Project")
	otherRel, err := h.repo.Queries.CreateRelease(
		t.Context(),
		db.CreateReleaseParams{
			ProjectID: other.ID,
			Version:   "9.9.9",
			StepsJson: "[]",
		},
	)
	if err != nil {
		t.Fatal(err)
	}
	otherDep, err := h.repo.Queries.CreateDeployment(
		t.Context(),
		db.CreateDeploymentParams{
			ReleaseID:     otherRel.ID,
			EnvironmentID: env.ID,
			Status:        "succeeded",
		},
	)
	if err != nil {
		t.Fatal(err)
	}
	ownDep, err := h.repo.Queries.CreateDeployment(
		t.Context(),
		db.CreateDeploymentParams{
			ReleaseID:     rel.ID,
			EnvironmentID: env.ID,
			Status:        "succeeded",
		},
	)
	if err != nil {
		t.Fatal(err)
	}
	// Global /deployments cards link into the owning project's detail page.
	globalList := get(h.authedClient(), "/deployments")
	wantOwnHref := fmt.Sprintf(`href="%s/deployments/%d"`, base, ownDep.ID)
	wantOtherHref := fmt.Sprintf(
		`href="/projects/%d/deployments/%d"`,
		other.ID,
		otherDep.ID,
	)
	if !strings.Contains(globalList, wantOwnHref) ||
		!strings.Contains(globalList, wantOtherHref) {
		t.Fatalf("global deployments list did not link to project detail pages")
	}
	// Project deployment detail renders inside project shell and blocks mismatch.
	detailBody := get(
		viewerSess.client,
		fmt.Sprintf("%s/deployments/%d", base, ownDep.ID),
	)
	if !strings.Contains(detailBody, `data-project-subnav`) ||
		!strings.Contains(
			detailBody,
			fmt.Sprintf(
				`<h2 class="text-2xl font-bold break-words">Deployment #%d</h2>`,
				ownDep.ID,
			),
		) ||
		!strings.Contains(detailBody, `href="/projects" class="menu-active"`) ||
		strings.Contains(detailBody, `aria-label="Breadcrumb"`) ||
		strings.Contains(detailBody, `x-data="backNavigation"`) ||
		strings.Contains(
			detailBody,
			`href="/deployments" class="menu-active"`,
		) {
		t.Fatalf(
			"project deployment detail missing project shell or leaked chrome",
		)
	}
	mismatchResp, err := h.authedClient().Get(
		fmt.Sprintf("%s%s/deployments/%d", h.server.URL, base, otherDep.ID),
	)
	if err != nil {
		t.Fatal(err)
	}
	mismatchResp.Body.Close()
	if mismatchResp.StatusCode != http.StatusNotFound {
		t.Fatalf(
			"mismatched project deployment detail: got %d, want 404",
			mismatchResp.StatusCode,
		)
	}
	// Runbook kind must return 404 (not 500) on project deployment detail.
	rbRel, err := h.repo.Queries.CreateRelease(
		t.Context(),
		db.CreateReleaseParams{
			ProjectID: proj.ID,
			Version:   "rb-1",
			StepsJson: "[]",
		},
	)
	if err != nil {
		t.Fatal(err)
	}
	if err := h.repo.Queries.SetRunbookReleaseKind(
		t.Context(),
		rbRel.ID,
	); err != nil {
		t.Fatal(err)
	}
	rbRun, err := h.repo.Queries.CreateDeployment(
		t.Context(),
		db.CreateDeploymentParams{
			ReleaseID:     rbRel.ID,
			EnvironmentID: env.ID,
			Status:        "succeeded",
		},
	)
	if err != nil {
		t.Fatal(err)
	}
	if err := h.repo.Queries.SetRunbookDeploymentKind(
		t.Context(),
		rbRun.ID,
	); err != nil {
		t.Fatal(err)
	}
	rbResp, err := h.authedClient().Get(
		fmt.Sprintf("%s%s/deployments/%d", h.server.URL, base, rbRun.ID),
	)
	if err != nil {
		t.Fatal(err)
	}
	rbResp.Body.Close()
	if rbResp.StatusCode != http.StatusNotFound {
		t.Fatalf(
			"runbook ID on project deployment detail: got %d, want 404",
			rbResp.StatusCode,
		)
	}
	// Scoped status polling preserves matching project_id and strips mismatch.
	matchedStatus := get(
		viewerSess.client,
		fmt.Sprintf("/deployments/%d/status?project_id=%d", ownDep.ID, proj.ID),
	)
	wantStatusURL := fmt.Sprintf(
		`hx-get="/deployments/%d/status?project_id=%d"`,
		ownDep.ID,
		proj.ID,
	)
	if !strings.Contains(matchedStatus, wantStatusURL) {
		t.Fatalf("matched status polling lost scoped project_id")
	}
	mismatchedStatus := get(
		viewerSess.client,
		fmt.Sprintf(
			"/deployments/%d/status?project_id=%d",
			ownDep.ID,
			other.ID,
		),
	)
	if strings.Contains(mismatchedStatus, "project_id=") {
		t.Fatalf("mismatched status polling retained foreign project_id")
	}
	if !strings.Contains(
		detailBody,
		fmt.Sprintf(
			`hx-get="/deployments/%d/status?project_id=%d"`,
			ownDep.ID,
			proj.ID,
		),
	) {
		t.Fatalf("project deployment detail missing scoped status polling URL")
	}
	projDep := get(
		viewerSess.client,
		fmt.Sprintf("%s/deployments?project_id=%d", base, other.ID),
	)
	if strings.Contains(projDep, `name="project_id"`) ||
		strings.Contains(projDep, "Other Project") ||
		!strings.Contains(projDep, wantOwnHref) ||
		!strings.Contains(
			projDep,
			"<title>Deployments — SubNav Project</title>",
		) ||
		!strings.Contains(projDep, `href="/projects" class="menu-active"`) ||
		strings.Contains(projDep, `href="/deployments" class="menu-active"`) ||
		strings.Contains(projDep, fmt.Sprintf(`href="%s/schedules"`, base)) {
		t.Fatalf(
			"project deployments page leaked global controls or other project",
		)
	}

	hxGet := func(client *http.Client, target, hxTarget string) string {
		t.Helper()
		req, err := http.NewRequest(http.MethodGet, h.server.URL+target, nil)
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("HX-Request", "true")
		req.Header.Set("HX-Target", hxTarget)
		resp, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, err := io.ReadAll(resp.Body)
		if err != nil {
			t.Fatal(err)
		}
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("HX GET %s: got %d", target, resp.StatusCode)
		}
		return string(b)
	}
	appended := hxGet(
		viewerSess.client,
		base+"/deployments?offset=50",
		"deployments-tbody",
	)
	if strings.Contains(appended, `data-project-subnav`) {
		t.Fatalf("append-only pagination unexpectedly emitted subnav")
	}
	// Non-member cannot access another project's deployments page.
	deniedResp, err := viewerSess.client.Get(
		fmt.Sprintf("%s/projects/%d/deployments", h.server.URL, other.ID),
	)
	if err != nil {
		t.Fatal(err)
	}
	deniedResp.Body.Close()
	if deniedResp.StatusCode != http.StatusForbidden {
		t.Fatalf(
			"non-member project deployments: got %d, want 403",
			deniedResp.StatusCode,
		)
	}

	for _, path := range []string{
		base,
		base + "/deployments",
		fmt.Sprintf("%s/deployments/%d", base, ownDep.ID),
		base + "/edit",
		base + "/project-templates",
		base + "/schedules",
	} {
		body := get(viewerSess.client, path)
		if !strings.Contains(body, `data-project-subnav`) ||
			!strings.Contains(
				body,
				fmt.Sprintf(`href="%s/edit#project-members"`, base),
			) ||
			!strings.Contains(body, "Settings are read-only.") {
			t.Errorf("%s: missing viewer subnav or read-only guidance", path)
		}
		navStart := strings.Index(body, `data-project-subnav`)
		navEnd := strings.Index(body[navStart:], `</nav>`)
		if navEnd < 0 ||
			strings.Count(
				body[navStart:navStart+navEnd],
				`aria-current="page"`,
			) != 1 {
			t.Errorf(
				"%s: expected exactly one aria-current=page in subnav",
				path,
			)
		}
		for _, suffix := range []string{
			"/schedules",
			"/project-templates/new",
			"/edit",
		} {
			if strings.Contains(
				body,
				fmt.Sprintf(`href="%s%s"`, base, suffix),
			) {
				t.Errorf("%s: viewer subnav leaked %s", path, suffix)
			}
		}
	}

	preview := hxGet(
		h.authedClient(),
		fmt.Sprintf("%s/rollouts?release_id=%d", base, rel.ID),
		"rollout-preview",
	)
	if !strings.Contains(preview, `id="project-subnav-rollouts"`) ||
		!strings.Contains(preview, `hx-swap-oob="outerHTML"`) ||
		!strings.Contains(preview, fmt.Sprintf(`href="%s"`, rolloutWithRel)) {
		t.Fatalf("rollout preview did not emit OOB Rollouts tab update")
	}
}
