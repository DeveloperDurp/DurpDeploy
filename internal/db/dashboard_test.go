package db_test

import (
	"context"
	"database/sql"
	"slices"
	"testing"

	"durpdeploy/internal/db"
	"durpdeploy/internal/testutil/sqlitefixture"
)

// The dashboard attention rule: failed and expired deployments surface only
// while no later attempt for the same project + environment has taken over.
// A newer attempt whose status is anything but a dead end (cancelled,
// rejected) supersedes the failure: an active attempt hides it, a success
// resolves it, a newer failure collapses it. pending_approval,
// awaiting_artifact_approval and cleanup_unconfirmed always surface;
// queued, pending, running and publishing_artifact belong to the running
// section; succeeded, cancelled and rejected never appear.
func TestListDashboardDeployments(t *testing.T) {
	ctx := context.Background()
	dbConn := sqlitefixture.Memory(t)
	q := db.New(dbConn)

	proj, err := q.CreateProject(ctx, db.CreateProjectParams{Name: "rules"})
	if err != nil {
		t.Fatalf("create project: %v", err)
	}
	env, err := q.CreateEnvironment(ctx, db.CreateEnvironmentParams{
		Name: "prod",
	})
	if err != nil {
		t.Fatalf("create environment: %v", err)
	}
	other, err := q.CreateEnvironment(ctx, db.CreateEnvironmentParams{
		Name: "dev",
	})
	if err != nil {
		t.Fatalf("create second environment: %v", err)
	}
	rel, err := q.CreateRelease(ctx, db.CreateReleaseParams{
		ProjectID: proj.ID, Version: "v1", StepsJson: "[]",
	})
	if err != nil {
		t.Fatalf("create release: %v", err)
	}
	otherRel, err := q.CreateRelease(ctx, db.CreateReleaseParams{
		ProjectID: proj.ID, Version: "v2", StepsJson: "[]",
	})
	if err != nil {
		t.Fatalf("create second release: %v", err)
	}

	// Attempts are spaced on distinct seconds so "newer attempt" checks
	// resolve on created_at alone. Rows mutate status like the runner does.
	var tick int64
	next := func(status string) int64 {
		t.Helper()
		tick++
		row, err := q.CreateDeployment(ctx, db.CreateDeploymentParams{
			ReleaseID:     rel.ID,
			EnvironmentID: env.ID,
			Status:        status,
			Forced:        0,
			Note:          sql.NullString{Valid: false},
		})
		if err != nil {
			t.Fatalf("create %s: %v", status, err)
		}
		if _, err := dbConn.ExecContext(ctx,
			"UPDATE deployments SET created_at = ? WHERE id = ?",
			1794100000+tick, row.ID); err != nil {
			t.Fatalf("backdate: %v", err)
		}
		return row.ID
	}
	morph := func(id int64, status string) {
		t.Helper()
		tick++
		if _, err := dbConn.ExecContext(ctx,
			"UPDATE deployments SET status = ?, created_at = ? WHERE id = ?",
			status, 1794100000+tick, id); err != nil {
			t.Fatalf("mutate to %s: %v", status, err)
		}
	}
	attention := []string{}
	want := func(expected []string) {
		t.Helper()
		attention = attention[:0]
		for _, part := range []string{"attention", "active"} {
			rows, err := q.ListDashboardDeployments(ctx,
				db.ListDashboardDeploymentsParams{
					IsAdmin: 1, UserID: 1, Section: part, RowLimit: 50,
				})
			if err != nil {
				t.Fatalf("%s rows: %v", part, err)
			}
			for _, row := range rows {
				attention = append(attention, row.Status)
			}
		}
		slices.Sort(attention)
		slices.Sort(expected)
		if !slices.Equal(attention, expected) {
			t.Fatalf("rows = %v, want %v", attention, expected)
		}
	}

	// Nothing exists: both sections empty.
	want(nil)
	next("running")
	next("failed")
	// Reserving the next rollout stage does not resolve a failure.
	reserved := next("waiting_rollout")
	// Unresolved failure surfaces beside the running deployment; the
	// alone-in-history success does not appear anywhere.
	want([]string{"failed", "running"})
	// The reserved deployment can run after a newer release has shipped.
	otherSuccess := next("succeeded")
	want([]string{"running"})
	if _, err := dbConn.ExecContext(ctx,
		"UPDATE deployments SET activated_seq = 10 WHERE id = ?", otherSuccess); err != nil {
		t.Fatal(err)
	}
	if _, err := dbConn.ExecContext(ctx,
		"UPDATE deployments SET activated_seq = 11, status = 'failed' WHERE id = ?", reserved); err != nil {
		t.Fatal(err)
	}
	want([]string{"failed", "running"})
	// A pending re-run takes over: the failure leaves attention and the
	// re-run joins running.
	attempt := next("pending")
	want([]string{"running", "pending"})
	// Cancelling the re-run is a dead end: the old failure resurfaces.
	morph(attempt, "cancelled")
	want([]string{"failed", "running"})
	// Success elsewhere does not resolve it: only the same project +
	// environment pairing counts.
	if _, err := q.CreateDeployment(ctx, db.CreateDeploymentParams{
		ReleaseID:     otherRel.ID,
		EnvironmentID: other.ID,
		Status:        "succeeded",
		Forced:        0,
	}); err != nil {
		t.Fatalf("create other env success: %v", err)
	}
	want([]string{"failed", "running"})
	// A successful retry resolves the failure for good.
	attempt = next("pending")
	want([]string{"running", "pending"})
	morph(attempt, "succeeded")
	want([]string{"running"})
	// Repeated failures collapse to the newest unresolved one.
	next("failed")
	want([]string{"failed", "running"})
	next("failed")
	want([]string{"failed", "running"})
	// Approval states and cleanup_unconfirmed always surface. Each takes
	// over the failure too: the newest unresolved attempt is the item.
	next("pending_approval")
	want([]string{"running", "pending_approval"})
	next("awaiting_artifact_approval")
	want([]string{"running", "pending_approval",
		"awaiting_artifact_approval"})
	next("cleanup_unconfirmed")
	want([]string{"running", "pending_approval",
		"awaiting_artifact_approval", "cleanup_unconfirmed"})
}

func TestListDashboardDeploymentsStepRetry(t *testing.T) {
	ctx := context.Background()
	dbConn := sqlitefixture.Memory(t)
	q := db.New(dbConn)

	proj, err := q.CreateProject(ctx, db.CreateProjectParams{Name: "retries"})
	if err != nil {
		t.Fatalf("create project: %v", err)
	}
	env, err := q.CreateEnvironment(ctx, db.CreateEnvironmentParams{
		Name: "unraid",
	})
	if err != nil {
		t.Fatalf("create environment: %v", err)
	}
	rel1, err := q.CreateRelease(ctx, db.CreateReleaseParams{
		ProjectID: proj.ID, Version: "v1", StepsJson: "[]",
	})
	if err != nil {
		t.Fatalf("create release v1: %v", err)
	}
	rel2, err := q.CreateRelease(ctx, db.CreateReleaseParams{
		ProjectID: proj.ID, Version: "v2", StepsJson: "[]",
	})
	if err != nil {
		t.Fatalf("create release v2: %v", err)
	}

	var tick int64
	createDep := func(
		relID int64,
		status string,
		checkMode, activatedSeq int64,
	) int64 {
		t.Helper()
		tick++
		row, err := q.CreateDeployment(ctx, db.CreateDeploymentParams{
			ReleaseID:        relID,
			EnvironmentID:    env.ID,
			Status:           status,
			AnsibleCheckMode: sql.NullInt64{Int64: checkMode, Valid: true},
			ActivatedSeq:     activatedSeq,
		})
		if err != nil {
			t.Fatalf("create deployment: %v", err)
		}
		if _, err := dbConn.ExecContext(ctx,
			"UPDATE deployments SET created_at = ? WHERE id = ?",
			1798290000+tick, row.ID); err != nil {
			t.Fatalf("set created_at: %v", err)
		}
		return row.ID
	}
	linkRetry := func(child, source, root, seq int64, agent string) {
		t.Helper()
		if _, err := q.CreateDeploymentStepRetry(
			ctx,
			db.CreateDeploymentStepRetryParams{
				ChildDeploymentID:  child,
				SourceDeploymentID: source,
				RootDeploymentID:   root,
				OriginalStepIndex:  0,
				OriginalAgentID: sql.NullString{
					String: agent,
					Valid:  agent != "",
				},
				RetrySequence: seq,
				CreatedAt:     1798290000 + tick,
			},
		); err != nil {
			t.Fatalf("link step retry: %v", err)
		}
	}
	attentionIDs := func() []int64 {
		t.Helper()
		rows, err := q.ListDashboardDeployments(
			ctx,
			db.ListDashboardDeploymentsParams{
				IsAdmin: 1, UserID: 1, Section: "attention", RowLimit: 50,
			},
		)
		if err != nil {
			t.Fatalf("list attention: %v", err)
		}
		ids := make([]int64, len(rows))
		for i, row := range rows {
			ids[i] = row.ID
		}
		return ids
	}

	root := createDep(rel1.ID, "failed", 0, 1)
	if got := attentionIDs(); !slices.Equal(got, []int64{root}) {
		t.Fatalf("root failure attention = %v, want [%d]", got, root)
	}

	// Failed retry keeps the root failure visible and does not duplicate it.
	retry1 := createDep(rel1.ID, "failed", 0, -1)
	linkRetry(retry1, root, root, 1, "")
	if got := attentionIDs(); !slices.Equal(got, []int64{root}) {
		t.Fatalf("after failed retry attention = %v, want [%d]", got, root)
	}

	// Succeeded check-mode retry does not resolve the real failure.
	checkRetry := createDep(rel1.ID, "succeeded", 1, -1)
	linkRetry(checkRetry, retry1, root, 2, "")
	if got := attentionIDs(); !slices.Equal(got, []int64{root}) {
		t.Fatalf("after check retry attention = %v, want [%d]", got, root)
	}

	// Succeeded legacy check-mode retry (NULL flag + check step) stays isolated.
	legacyCheck := createDep(rel1.ID, "succeeded", 0, -1)
	if _, err := dbConn.ExecContext(
		ctx,
		"UPDATE deployments SET ansible_check_mode = NULL WHERE id = ?",
		legacyCheck,
	); err != nil {
		t.Fatalf("clear ansible_check_mode: %v", err)
	}
	if _, err := dbConn.ExecContext(
		ctx,
		`INSERT INTO deployment_steps (
			deployment_id, step_index, name, script_body, timeout_seconds,
			max_retries, execution_target, container_image, variable_names,
			network_mode, included, kind, ansible_json
		) VALUES (?, 0, 'check', '', 0, 0, 'local', '', '', '', 1, 'ansible', '{"check":true}')`,
		legacyCheck,
	); err != nil {
		t.Fatalf("insert legacy check step: %v", err)
	}
	linkRetry(legacyCheck, retry1, root, 3, "")
	if got := attentionIDs(); !slices.Equal(got, []int64{root}) {
		t.Fatalf(
			"after legacy check retry attention = %v, want [%d]",
			got,
			root,
		)
	}

	// Succeeded single-agent fan-out retry leaves the root failure visible.
	agentRetry := createDep(rel1.ID, "succeeded", 0, -1)
	linkRetry(agentRetry, retry1, root, 4, "agent-a")
	if got := attentionIDs(); !slices.Equal(got, []int64{root}) {
		t.Fatalf("after agent retry attention = %v, want [%d]", got, root)
	}

	// Succeeded chained non-agent-scoped retry clears its own root failure.
	retry2 := createDep(rel1.ID, "succeeded", 0, -1)
	linkRetry(retry2, retry1, root, 5, "")
	if got := attentionIDs(); len(got) != 0 {
		t.Fatalf("after succeeded root retry attention = %v, want []", got)
	}

	// Positive activated_seq ordering also clears its own root failure.
	seqRoot := createDep(rel1.ID, "failed", 0, 10)
	seqRetry := createDep(rel1.ID, "succeeded", 0, 11)
	linkRetry(seqRetry, seqRoot, seqRoot, 1, "")
	if got := attentionIDs(); len(got) != 0 {
		t.Fatalf("after positive-seq root retry attention = %v, want []", got)
	}

	// A newer failed release stays visible when an older root retry succeeds.
	v2Fail := createDep(rel2.ID, "failed", 0, 20)
	retryAfterV2 := createDep(rel1.ID, "succeeded", 0, -1)
	linkRetry(retryAfterV2, retry1, root, 6, "")
	if got := attentionIDs(); !slices.Equal(got, []int64{v2Fail}) {
		t.Fatalf(
			"after older root retry attention = %v, want [%d]",
			got, v2Fail,
		)
	}
}
