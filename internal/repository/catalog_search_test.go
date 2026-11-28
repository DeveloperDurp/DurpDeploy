package repository

import (
	"database/sql"
	"testing"

	"github.com/stretchr/testify/require"

	"durpdeploy/internal/db"
)

func TestCatalogSearchBackendParity(t *testing.T) {
	forEachDeploymentCreationEngine(t, func(t *testing.T, engine string) {
		r, _ := openDeploymentCreationEngine(
			t,
			newDeploymentCreationEngine(t, engine),
		)
		project, err := r.Queries.CreateProject(
			t.Context(),
			db.CreateProjectParams{Name: "Catalog"},
		)
		require.NoError(t, err)
		release, err := r.Queries.CreateRelease(
			t.Context(),
			db.CreateReleaseParams{
				ProjectID: project.ID,
				Version:   "1.0.0",
				StepsJson: "[]",
			},
		)
		require.NoError(t, err)
		for _, name := range []string{"Needle%_[!]", "Needle anything"} {
			env, err := r.Queries.CreateEnvironment(
				t.Context(),
				db.CreateEnvironmentParams{Name: name},
			)
			require.NoError(t, err)
			_, err = r.Queries.CreateDeployment(
				t.Context(),
				db.CreateDeploymentParams{
					ReleaseID:     release.ID,
					EnvironmentID: env.ID,
					Status:        "succeeded",
				},
			)
			require.NoError(t, err)
		}
		pattern := sql.NullString{String: "%needle!%!_![!!]%", Valid: true}
		envs, err := r.Queries.ListEnvironmentsPaginated(
			t.Context(),
			db.ListEnvironmentsPaginatedParams{FQuery: pattern, Limit: 1},
		)
		require.NoError(t, err)
		require.Len(t, envs, 1)
		require.Equal(t, "Needle%_[!]", envs[0].Name)
		total, err := r.Queries.CountEnvironmentsMatching(t.Context(), pattern)
		require.NoError(t, err)
		require.EqualValues(t, 1, total)
		for _, admin := range []int64{0, 1} {
			rows, err := r.Queries.ListDeploymentsWithRefsFiltered(
				t.Context(),
				db.ListDeploymentsWithRefsFilteredParams{
					FQuery:    pattern,
					IsAdmin:   admin,
					PageLimit: 1,
				},
			)
			require.NoError(t, err)
			require.Len(t, rows, int(admin))
			total, err := r.Queries.CountDeploymentsWithRefsFiltered(
				t.Context(),
				db.CountDeploymentsWithRefsFilteredParams{
					FQuery:  pattern,
					IsAdmin: admin,
				},
			)
			require.NoError(t, err)
			require.Equal(t, admin, total)
		}
	})
}
