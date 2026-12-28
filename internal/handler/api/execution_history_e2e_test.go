//go:build e2e

package api_test

import (
	"fmt"
	"strings"
	"testing"

	"durpdeploy/internal/db"
	"durpdeploy/internal/events"
)

func projectHistoryFixture(
	t *testing.T,
) (*artifactE2E, db.Deployment, db.RunbookExecution) {
	t.Helper()
	f := newArtifactE2E(t)
	f.project = createProjectForRetryTest(t, f, "Storefront")
	f.environment = createNamedEnv(t, f, "Staging")
	release := verificationRelease(t, f, "2.8.1")
	deployment := seedDeployment(
		t,
		f.h.repo,
		release.ID,
		f.environment.ID,
		"failed",
	)
	book := createDeletionRunbook(t, f, "Refresh search index")
	var execution db.RunbookExecution
	decodeStepLogTest(
		t,
		f.api(
			t,
			"POST",
			fmt.Sprintf("%s/runbooks/%d/executions", f.base(), book.Runbook.ID),
			map[string]int64{
				"environment_id": createNamedEnv(t, f, "Production").ID,
			},
			201,
		),
		&execution,
	)
	f.completion(t, execution.DeploymentID, events.RunbookSucceeded)
	return f, deployment, execution
}

func TestProjectExecutionHistoryAPIWebE2E(t *testing.T) {
	f, d, x := projectHistoryFixture(t)
	path := f.base() + "/execution-history"
	web := fmt.Sprintf("/projects/%d/deployments", f.project.ID)
	type page struct {
		Items      []db.ListProjectExecutionHistoryRow
		Total      int64
		SnapshotID int64  `json:"snapshot_id"`
		NextCursor string `json:"next_cursor"`
	}
	get := func(query string, total int64) page {
		t.Helper()
		var p page
		decodeStepLogTest(t, f.api(t, "GET", path+query, nil, 200), &p)
		if p.Total != total {
			t.Fatalf("%s: %+v", query, p)
		}
		return p
	}
	first := get("?limit=1", 2)
	if len(first.Items) != 1 || first.Items[0].Kind != "runbook" ||
		first.Items[0].ID != x.ID || first.Items[0].Name != "Refresh search index" ||
		first.Items[0].Version != "1" || first.SnapshotID == 0 {
		t.Fatalf("first page: %+v", first)
	}
	if p := get("?type=deployment", 1); len(p.Items) != 1 ||
		p.Items[0].ID != d.ID ||
		p.Items[0].Kind != "deployment" {
		t.Fatalf("deployment: %+v", p)
	}
	get(fmt.Sprintf("?type=runbook&q=%%23%d", x.ID), 1)
	if x.ID == d.ID {
		get(fmt.Sprintf("?q=%%23%d", x.ID), 2)
	}
	get(
		fmt.Sprintf(
			"?type=all&q=INDEX&status=succeeded&env_id=%d&from=%d&to=%d",
			first.Items[0].EnvironmentID,
			x.CreatedAt,
			x.CreatedAt,
		),
		1,
	)
	get("?type=runbook&status=failed", 0)
	get("?q=%25", 0)
	get("?offset=10", 2)
	for _, q := range []string{
		"?type=other", "?snapshot_id=-1", "?cursor=oops", "?cursor=10.1&offset=1",
	} {
		f.api(t, "GET", path+q, nil, 400)
		f.web(t, "GET", web+q, nil, 400)
	}
	body := f.web(t, "GET", web, nil, 200)
	runLink := fmt.Sprintf(
		`href="/projects/%d/runbooks/executions/%d"`,
		f.project.ID,
		x.ID,
	)
	depLink := fmt.Sprintf(`href="%s/%d"`, web, d.ID)
	if !strings.Contains(body, runLink) ||
		strings.Index(body, depLink) <= strings.Index(body, runLink) ||
		!strings.Contains(body, "Matching executions: 2.") {
		t.Fatal("missing or unordered project links")
	}
	body = f.web(t, "GET", web+"?type=runbook&status=failed", nil, 200)
	if !strings.Contains(body, "No runbook executions match") {
		t.Fatal("missing filtered empty state")
	}
	if strings.Contains(f.web(t, "GET", "/deployments", nil, 200), runLink) {
		t.Fatal("global page includes runbooks")
	}
	var legacy page
	decodeStepLogTest(
		t,
		f.api(t, "GET", f.base()+"/deployments", nil, 200),
		&legacy,
	)
	if legacy.Total != 1 || len(legacy.Items) != 1 ||
		legacy.Items[0].ID != d.ID {
		t.Fatalf("legacy history: %+v", legacy)
	}
	seedDeployment(t, f.h.repo, d.ReleaseID, d.EnvironmentID, "succeeded")
	next := get(
		fmt.Sprintf("?limit=1&offset=1&snapshot_id=%d", first.SnapshotID),
		2,
	)
	if len(next.Items) != 1 || next.Items[0].Kind != "deployment" ||
		next.Items[0].ID != d.ID {
		t.Fatalf("second page: %+v", next)
	}
	get("", 3)
	// A run above the previous page boundary now matches. An offset would
	// show the last row of the first page twice.
	pending := seedDeployment(
		t,
		f.h.repo,
		d.ReleaseID,
		d.EnvironmentID,
		"running",
	)
	seedDeployment(t, f.h.repo, d.ReleaseID, d.EnvironmentID, "succeeded")
	first = get("?limit=2&status=succeeded", 3)
	if first.NextCursor == "" {
		t.Fatal("missing continuation")
	}
	if err := f.h.repo.Queries.UpdateDeploymentStatus(t.Context(),
		db.UpdateDeploymentStatusParams{ID: pending.ID, Status: "succeeded"},
	); err != nil {
		t.Fatal(err)
	}
	next = get(fmt.Sprintf(
		"?limit=2&status=succeeded&snapshot_id=%d&cursor=%s",
		first.SnapshotID, first.NextCursor,
	), 4)
	if len(next.Items) != 1 || next.Items[0].Kind != "runbook" ||
		next.Items[0].ID != x.ID || next.NextCursor != "" {
		t.Fatalf("status change moved the page boundary: %+v", next)
	}
	viewer, uid := newDeletionMember(t, f, "viewer")
	viewer.api(t, "GET", path, nil, 403)
	viewer.web(t, "GET", web, nil, 403)
	f.api(
		t,
		"POST",
		f.base()+"/members",
		map[string]any{"user_id": uid, "role": "viewer"},
		201,
	)
	viewer.api(t, "GET", path, nil, 200)
	body = viewer.web(t, "GET", web+"?type=runbook", nil, 200)
	if !strings.Contains(body, runLink) ||
		strings.Contains(body, depLink) ||
		!strings.Contains(body, first.Items[0].EnvironmentName) {
		t.Fatal("viewer runbook history")
	}
	other := seedProject(t, f.h.repo)
	f.token = mintProjectToken(t, f, "viewer", f.project.ID).ID
	get("?type=runbook", 1)
	f.api(
		t,
		"GET",
		fmt.Sprintf("/api/v1/projects/%d/execution-history", other.ID),
		nil,
		403,
	)
}
