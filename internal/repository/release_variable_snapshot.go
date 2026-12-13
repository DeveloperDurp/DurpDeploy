package repository

import (
	"context"

	"durpdeploy/internal/db"
)

func (r *Repository) PrepareReleaseVariables(
	ctx context.Context,
	projectID int64,
) ([]db.CreateReleaseVariableParams, error) {
	rows, _, err := r.prepareReleaseVariables(ctx, projectID)
	return rows, err
}

func (r *Repository) prepareReleaseVariables(
	ctx context.Context,
	projectID int64,
) ([]db.CreateReleaseVariableParams, string, error) {
	variables, err := r.ListVariablesByProject(ctx, projectID)
	if err != nil {
		return nil, "list variables", err
	}
	rows := make([]db.CreateReleaseVariableParams, len(variables))
	for index, variable := range variables {
		if err := rejectReservedArtifactVariable(variable.Name); err != nil {
			return nil, "", err
		}
		value, err := r.EncryptValue(variable.Value)
		if err != nil {
			return nil, "encrypt variable", err
		}
		rows[index] = db.CreateReleaseVariableParams{
			Name:          variable.Name,
			Value:         value,
			EnvironmentID: variable.EnvironmentID,
			Secret:        variable.Secret,
			HelmPath:      variable.HelmPath,
		}
	}
	return rows, "", nil
}

func InsertPreparedReleaseVariables(
	ctx context.Context,
	q *db.Queries,
	releaseID int64,
	rows []db.CreateReleaseVariableParams,
) error {
	for _, row := range rows {
		row.ReleaseID = releaseID
		if _, err := q.CreateReleaseVariable(ctx, row); err != nil {
			return err
		}
	}
	return nil
}
