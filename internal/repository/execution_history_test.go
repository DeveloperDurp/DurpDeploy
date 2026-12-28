package repository

import (
	"database/sql"
	"testing"

	"github.com/stretchr/testify/require"

	"durpdeploy/internal/db"
)

func TestProjectExecutionHistoryBackendParity(t *testing.T) {
	forEachDeploymentCreationEngine(t, func(t *testing.T, engine string) {
		r, _ := openDeploymentCreationEngine(
			t,
			newDeploymentCreationEngine(t, engine),
		)
		ctx := t.Context()
		filter := db.ListProjectExecutionHistoryParams{
			ProjectID: 1,
			PageLimit: 10,
		}
		book, _, err := r.SaveRunbook(ctx, RunbookSave{
			ProjectID: 1, Name: "Refresh_100%", StepsJSON: "[]",
		})
		require.NoError(t, err)
		rows, total, err := r.ProjectExecutionHistory(ctx, filter)
		require.NoError(t, err)
		require.Empty(t, rows)
		require.Zero(t, total)

		x, _, err := r.CreateRunbookExecution(ctx, RunbookExecutionRequest{
			ProjectID: 1, RunbookID: book.ID, EnvironmentID: 1,
		})
		require.NoError(t, err)
		rows, total, err = r.ProjectExecutionHistory(ctx, filter)
		require.NoError(t, err)
		require.Len(t, rows, 1)
		require.EqualValues(t, 1, total)
		require.Equal(t, x.ID, rows[0].ID)
		require.Equal(t, "runbook", rows[0].Kind)
		require.Equal(t, "1", rows[0].Version)

		d, err := r.Queries.CreateDeployment(ctx, db.CreateDeploymentParams{
			EnvironmentID: 1, ReleaseID: 1, Status: "failed",
		})
		require.NoError(t, err)
		rows, total, err = r.ProjectExecutionHistory(ctx, filter)
		require.NoError(t, err)
		require.Len(t, rows, 2)
		require.EqualValues(t, 2, total)
		require.Equal(t, d.ID, rows[0].ID)
		require.Equal(t, "deployment", rows[0].Kind)
		filter.BeforeTime, filter.BeforeID = rows[0].CreatedAt, rows[0].DeploymentID
		rows, total, err = r.ProjectExecutionHistory(ctx, filter)
		require.NoError(t, err)
		require.Len(t, rows, 1)
		require.EqualValues(t, 2, total)
		require.Equal(t, "runbook", rows[0].Kind)
		require.EqualValues(t, 2, rows[0].RowNum)
		filter.BeforeTime, filter.BeforeID = rows[0].CreatedAt, rows[0].DeploymentID
		rows, total, err = r.ProjectExecutionHistory(ctx, filter)
		require.NoError(t, err)
		require.Empty(t, rows)
		require.EqualValues(t, 2, total)
		filter.BeforeTime, filter.BeforeID = 0, 0
		filter.FQuery = sql.NullString{String: "%refresh!_100!%%", Valid: true}
		filter.PublicID = x.ID
		rows, total, err = r.ProjectExecutionHistory(ctx, filter)
		require.NoError(t, err)
		require.Len(t, rows, 1)
		require.EqualValues(t, 1, total)
		require.Equal(t, book.Name, rows[0].Name)
	})
}
