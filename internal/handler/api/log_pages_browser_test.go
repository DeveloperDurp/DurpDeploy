//go:build e2e && packagebrowser

package api_test

import (
	"database/sql"
	"fmt"
	"testing"

	"durpdeploy/internal/db"
	"durpdeploy/internal/repository"
)

func TestDeploymentLogHistoryBrowserE2E(t *testing.T) {
	f := newArtifactE2E(t)
	release, err := f.h.repo.Queries.CreateRelease(t.Context(),
		db.CreateReleaseParams{ProjectID: f.project.ID, Version: "history",
			StepsJson: `[{"name":"Quiet"},{"name":"Noisy"}]`})
	if err != nil {
		t.Fatal(err)
	}
	d := seedDeployment(t, f.h.repo, release.ID, f.environment.ID, "running")
	_, err = f.h.repo.Queries.CreateStepDeploymentLog(
		t.Context(),
		db.CreateStepDeploymentLogParams{
			DeploymentID: d.ID,
			Line:         "quiet-start",
			StepIndex:    sql.NullInt64{Int64: 0, Valid: true},
			StepName:     sql.NullString{String: "Quiet", Valid: true},
			StepState:    sql.NullString{String: "running", Valid: true},
		},
	)
	if err != nil {
		t.Fatal(err)
	}
	assertBrowserLogHistory(t, f, d.ID,
		fmt.Sprintf("/deployments/%d", d.ID), "deploymentStepLogs")
}

func TestRunbookLogHistoryBrowserE2E(t *testing.T) {
	f := newArtifactE2E(t)
	book, _, err := f.h.repo.SaveRunbook(t.Context(), repository.RunbookSave{
		ProjectID: f.project.ID, Name: "log-pages", StepsJSON: "[]",
	})
	if err != nil {
		t.Fatal(err)
	}
	execution, result, err := f.h.repo.CreateRunbookExecution(t.Context(),
		repository.RunbookExecutionRequest{ProjectID: f.project.ID,
			RunbookID: book.ID, EnvironmentID: f.environment.ID})
	if err != nil {
		t.Fatal(err)
	}
	assertBrowserLogHistory(t, f, result.Deployment.ID,
		fmt.Sprintf("/projects/%d/runbooks/executions/%d",
			f.project.ID, execution.ID), "deploymentStream")
}

func assertBrowserLogHistory(
	t *testing.T, f *artifactE2E, deploymentID int64, path, component string,
) {
	t.Helper()
	// Given: initial history exceeds the browser window.
	seedLargeLogCursor(t, f, deploymentID)
	seedLogPageRows(t, f, deploymentID)
	b := startPackageBrowser(t)
	b.setStepLogSession(t, f.baseURL, f.session)
	b.navigateBackTest(t, f.baseURL+path)
	limit := repository.LogPageLimit
	rowSelector := `[data-log-id]`
	if component == "deploymentStepLogs" {
		rowSelector = `details[data-step-index="1"] [data-log-id]`
		b.wait(t, `document.querySelector('details[data-step-index="1"]')`)
		b.evaluate(
			t,
			`document.querySelector('details[data-step-index="1"]').open = true; true`,
		)
	}
	b.wait(
		t,
		fmt.Sprintf(
			`document.querySelectorAll(%q).length === %d`,
			rowSelector,
			limit,
		),
	)
	// When: enough live output arrives to evict both initial and live rows.
	seedLogPageRows(t, f, deploymentID)
	last, err := f.h.repo.Queries.CreateStepDeploymentLog(t.Context(),
		db.CreateStepDeploymentLogParams{
			DeploymentID: deploymentID,
			StepIndex: sql.NullInt64{
				Int64: 1,
				Valid: component == "deploymentStepLogs",
			},
			StepName: sql.NullString{
				String: "Noisy",
				Valid:  component == "deploymentStepLogs",
			},
			Line: "latest-marker <img src=x onerror=alert(1)>",
		})
	if err != nil {
		t.Fatal(err)
	}
	f.h.runner.Broker().Broadcast(deploymentID, "wake")
	b.wait(
		t,
		fmt.Sprintf(`document.querySelector('[data-log-id="%d"]')`, last.ID),
	)
	// Then: only the default window of distinct rows remains, as plain text.
	b.wait(t, fmt.Sprintf(
		`(() => { const rows = [...document.querySelectorAll(%q)]; return rows.length === %d && new Set(rows.map(row => row.dataset.logId)).size === %d && !document.querySelector('img[src=x]'); })()`,
		rowSelector,
		limit,
		limit,
	))
	oldestID := last.ID - (limit - 1)
	if component == "deploymentStepLogs" {
		b.wait(t, fmt.Sprintf(
			`[...document.querySelectorAll(%q)].every(row => BigInt(row.dataset.logId) >= BigInt('%d') && BigInt(row.dataset.logId) <= BigInt('%d')) && Alpine.$data(document.querySelector('[x-data^="deploymentStepLogs"]')).panels[1].olderBefore === '%d'`,
			rowSelector,
			oldestID,
			last.ID,
			oldestID,
		))
		b.wait(
			t,
			`document.querySelector('[data-step-index="0"] .badge').textContent === 'Running'`,
		)
		b.logPreviewScreenshot(t, component+"-bounded-live")
		// Per-step Older logs prepends earlier rows in place without reloading.
		b.evaluate(
			t,
			`document.querySelector('details[data-step-index="1"] [data-step-older-logs]').click(); true`,
		)
		b.wait(t, fmt.Sprintf(
			`document.querySelector('[data-log-id="%d"]') && document.querySelector('[data-log-id="%d"]') && location.search === ''`,
			oldestID-1,
			oldestID,
		))
		// Subsequent live SSE rows (including during the render tick) must not
		// be dropped or evict explicitly loaded older history.
		afterOlder, err := f.h.repo.Queries.CreateStepDeploymentLog(t.Context(),
			db.CreateStepDeploymentLogParams{
				DeploymentID: deploymentID,
				StepIndex:    sql.NullInt64{Int64: 1, Valid: true},
				StepName:     sql.NullString{String: "Noisy", Valid: true},
				Line:         "after-older-marker",
			})
		if err != nil {
			t.Fatal(err)
		}
		f.h.runner.Broker().Broadcast(deploymentID, "wake")
		b.wait(t, fmt.Sprintf(
			`document.querySelector('[data-log-id="%d"]') && document.querySelector('[data-log-id="%d"]') && Alpine.$data(document.querySelector('[x-data^="deploymentStepLogs"]')).panels[1].pending.length === 0`,
			afterOlder.ID,
			oldestID-1,
		))
		b.logPreviewScreenshot(t, component+"-older")
	} else {
		b.wait(t, fmt.Sprintf(
			`[...document.querySelectorAll('[data-log-id]')].every(row => BigInt(row.dataset.logId) >= BigInt('%d') && BigInt(row.dataset.logId) <= BigInt('%d')) && new URL(document.querySelector('[data-older-logs]').href).searchParams.get('before') === '%d'`,
			oldestID,
			last.ID,
			oldestID,
		))
		b.captureStepLogs(t, component+"-bounded-live")
		// Older navigation pauses the stream, and latest navigation resumes it.
		b.evaluate(t, `document.querySelector('[data-older-logs]').click(); true`)
		b.wait(
			t,
			`document.readyState === 'complete' && location.search.includes('before=') && document.body.textContent.includes('Live updates are paused')`,
		)
		b.wait(t, fmt.Sprintf(
			`document.querySelector('[data-log-id="%d"]') && !document.querySelector('[data-log-id="%d"]')`,
			oldestID-1,
			oldestID,
		))
		if string(
			b.evaluate(
				t,
				fmt.Sprintf(
					`document.querySelector('[x-data^="%s"]') === null || Alpine.$data(document.querySelector('[x-data^="%s"]')).source === null`,
					component,
					component,
				),
			),
		) != "true" {
			t.Fatal("historical page opened a live stream")
		}
		b.captureStepLogs(t, component+"-older")
		b.evaluate(
			t,
			`([...document.querySelectorAll('a')].find(a => a.textContent.trim() === 'Latest logs')).click(); true`,
		)
		b.wait(
			t,
			fmt.Sprintf(
				`document.readyState === 'complete' && location.search === '' && document.querySelector('[data-log-id="%d"]')`,
				last.ID,
			),
		)
	}
	if err := f.h.repo.Queries.UpdateDeploymentStatus(
		t.Context(),
		db.UpdateDeploymentStatusParams{
			ID:     deploymentID,
			Status: "succeeded",
		},
	); err != nil {
		t.Fatal(err)
	}
	f.h.runner.Broker().Broadcast(deploymentID, "complete")
	b.wait(
		t,
		fmt.Sprintf(
			`Alpine.$data(document.querySelector('[x-data^="%s"]')).source === null`,
			component,
		),
	)
	f.assertBrowserLogBytes(t, b, logHistoryTarget{
		DeploymentID: deploymentID, WebPath: path, Component: component,
	})
}
