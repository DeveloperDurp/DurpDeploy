package repository

import (
	"database/sql"
	"math"
	"testing"

	"durpdeploy/internal/db"
)

func seedLogPageTestRows(
	t *testing.T,
	repo *Repository,
	deploymentID int64,
) db.DeploymentLog {
	t.Helper()
	// Given: state metadata is older than the current output window.
	var state db.DeploymentLog
	err := repo.WithTx(t.Context(), func(q *db.Queries) error {
		var err error
		state, err = q.CreateStepDeploymentLog(t.Context(),
			db.CreateStepDeploymentLogParams{
				DeploymentID: deploymentID,
				Line:         "start",
				StepIndex:    sql.NullInt64{Int64: 0, Valid: true},
				StepName:     sql.NullString{String: "step", Valid: true},
				StepState: sql.NullString{
					String: "running",
					Valid:  true,
				},
			})
		if err != nil {
			return err
		}
		for range int(LogPageLimit) + 1 {
			if _, err := q.CreateStepDeploymentLog(
				t.Context(),
				db.CreateStepDeploymentLogParams{
					DeploymentID: deploymentID,
					Line:         "output",
					StepIndex:    state.StepIndex,
					StepName:     state.StepName,
				},
			); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return state
}

func assertLogPageCursors(
	t *testing.T,
	repo *Repository,
	deploymentID int64,
	page LogPage,
) {
	t.Helper()
	for _, cursor := range []int64{math.MaxInt32 + 1, math.MaxInt64} {
		large, err := repo.ReadLogPage(t.Context(), deploymentID, cursor)
		if err != nil {
			t.Fatalf("read 64-bit cursor %d: %v", cursor, err)
		}
		if len(large.Items) != int(LogPageLimit) ||
			large.LastID != page.LastID {
			t.Fatalf("incorrect page for 64-bit cursor %d", cursor)
		}
	}
}

func assertStepAndMessagePages(
	t *testing.T,
	repo *Repository,
	deploymentID int64,
	stateID int64,
	lastID int64,
) {
	t.Helper()
	latestID, err := repo.ReadLatestLogID(t.Context(), deploymentID)
	if err != nil || latestID != lastID {
		t.Fatalf("latest log ID = %d (want %d), err=%v",
			latestID, lastID, err)
	}
	stepZero := int64(0)
	stepPage, err := repo.ReadLogPageForStep(
		t.Context(), deploymentID, 0, &stepZero,
	)
	if err != nil || len(stepPage.Items) != int(LogPageLimit) ||
		stepPage.NextBefore == 0 {
		t.Fatalf("step 0 page = %d items, next=%d, err=%v",
			len(stepPage.Items), stepPage.NextBefore, err)
	}
	messagesIdx := int64(-1)
	msgPage, err := repo.ReadLogPageForStep(
		t.Context(), deploymentID, 0, &messagesIdx,
	)
	if err != nil || len(msgPage.Items) != 0 {
		t.Fatalf("messages page = %+v, err=%v", msgPage.Items, err)
	}
	badIdx := int64(-2)
	if _, err := repo.ReadLogPageForStep(
		t.Context(), deploymentID, 0, &badIdx,
	); err == nil {
		t.Fatal("expected error for step_index=-2")
	}
	bounded, err := repo.ReadLogPageForStepThrough(
		t.Context(), deploymentID, stateID, &stepZero,
	)
	if err != nil || len(bounded.Items) != 1 ||
		bounded.Items[0].ID != stateID {
		t.Fatalf("bounded step page = %+v, err=%v", bounded.Items, err)
	}
}

func TestLogPagesAcrossDatabases(t *testing.T) {
	forEachDeploymentCreationEngine(t, func(t *testing.T, name string) {
		repo, _ := openDeploymentCreationEngine(t,
			newDeploymentCreationEngine(t, name))
		deployment, err := repo.Queries.CreateDeployment(
			t.Context(),
			db.CreateDeploymentParams{
				ReleaseID:     1,
				EnvironmentID: 1,
				Status:        "running",
			},
		)
		if err != nil {
			t.Fatal(err)
		}
		state := seedLogPageTestRows(t, repo, deployment.ID)
		// When: newest and older pages are read through the database adapter.
		page, err := repo.ReadLogPage(t.Context(), deployment.ID, 0)
		if err != nil {
			t.Fatal(err)
		}
		older, err := repo.ReadLogPage(
			t.Context(),
			deployment.ID,
			page.NextBefore,
		)
		if err != nil {
			t.Fatal(err)
		}
		// Then: pages do not overlap and metadata preserves the older state.
		if len(page.Items) != int(LogPageLimit) || len(older.Items) != 2 ||
			older.NextBefore != 0 || older.LastID >= page.Items[0].ID {
			t.Fatal("invalid page boundaries")
		}
		assertLogPageCursors(t, repo, deployment.ID, page)
		states, err := repo.Queries.ListDeploymentLogStateMetadata(
			t.Context(),
			db.ListDeploymentLogStateMetadataParams{
				DeploymentID: deployment.ID,
				LastID:       page.LastID,
			},
		)
		if err != nil {
			t.Fatal(err)
		}
		if len(states) != 1 || states[0].StepState.String != "running" ||
			states[0].ID != state.ID {
			t.Fatalf("state metadata = %+v", states)
		}
		assertStepAndMessagePages(
			t, repo, deployment.ID, state.ID, page.LastID,
		)
	})
}
