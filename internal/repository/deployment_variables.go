package repository

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"sort"

	"durpdeploy/internal/containerenv"
	"durpdeploy/internal/db"
)

// ListDeploymentVariables returns the values captured for this execution.
// Lifecycle edits affect the next deployment, including re-runs.
func (r *Repository) ListDeploymentVariables(
	ctx context.Context, deploymentID int64,
) ([]db.ReleaseVariable, error) {
	return r.deploymentVariables(ctx, r.Queries, deploymentID)
}

func (r *Repository) deploymentVariables(
	ctx context.Context, q *db.Queries, deploymentID int64,
) ([]db.ReleaseVariable, error) {
	row, err := q.GetDeploymentVariableSnapshot(ctx, deploymentID)
	if errors.Is(err, sql.ErrNoRows) {
		// Legacy executions retain their original release snapshot.
		deployment, loadErr := q.GetDeployment(ctx, deploymentID)
		if loadErr != nil {
			return nil, loadErr
		}
		txRepo := *r
		txRepo.Queries = q
		legacy, loadErr := txRepo.ListReleaseVariablesByRelease(
			ctx, deployment.ReleaseID,
		)
		if loadErr != nil {
			return nil, loadErr
		}
		// Rotation can commit a legacy capture between the initial lookup
		// and fallback read. Prefer that capture before returning values.
		row, err = q.GetDeploymentVariableSnapshot(ctx, deploymentID)
		if errors.Is(err, sql.ErrNoRows) {
			return legacy, nil
		}
	}
	if err != nil {
		return nil, fmt.Errorf("get deployment variables: %w", err)
	}
	return r.decodeDeploymentVariables(row.Value)
}

func (r *Repository) decodeDeploymentVariables(
	value string,
) ([]db.ReleaseVariable, error) {
	plain, err := r.decryptValue(sql.NullString{String: value, Valid: true})
	if err != nil {
		return nil, fmt.Errorf("decrypt deployment variables: %w", err)
	}
	var variables []db.ReleaseVariable
	if err := json.Unmarshal([]byte(plain.String), &variables); err != nil {
		return nil, fmt.Errorf("decode deployment variables: %w", err)
	}
	return variables, nil
}

func (r *Repository) snapshotDeploymentVariables(
	ctx context.Context, q *db.Queries, deployment db.Deployment,
	variables []db.ReleaseVariable,
) error {
	if variables == nil {
		var err error
		variables, err = r.deploymentVariableInputs(ctx, deployment.ReleaseID)
		if err != nil {
			return err
		}
	}
	value, err := json.Marshal(variables)
	if err != nil {
		return fmt.Errorf("encode deployment variables: %w", err)
	}
	encrypted, err := r.encryptValue(
		sql.NullString{String: string(value), Valid: true},
	)
	if err != nil {
		return fmt.Errorf("encrypt deployment variables: %w", err)
	}
	return q.CreateDeploymentVariableSnapshot(
		ctx,
		db.CreateDeploymentVariableSnapshotParams{
			DeploymentID: deployment.ID, Value: encrypted.String,
		},
	)
}

func (r *Repository) deploymentVariableInputs(
	ctx context.Context, releaseID int64,
) ([]db.ReleaseVariable, error) {
	release, err := r.Queries.GetRelease(ctx, releaseID)
	if err != nil {
		return nil, err
	}
	project, err := r.Queries.GetProject(ctx, release.ProjectID)
	if err != nil {
		return nil, err
	}
	return r.projectDeploymentVariables(ctx, project, release.ID)
}

func (r *Repository) projectDeploymentVariables(
	ctx context.Context,
	project db.Project,
	releaseID int64,
) ([]db.ReleaseVariable, error) {
	local, err := r.ListReleaseVariablesByRelease(ctx, releaseID)
	if err != nil {
		return nil, err
	}
	sort.SliceStable(
		local,
		func(i, j int) bool { return local[i].ID < local[j].ID },
	)
	// Resolve overrides against the release snapshot.
	inherited, err := r.InheritedVariables(ctx, project, nil)
	if err != nil {
		return nil, err
	}
	overrides := make(map[variableScope]bool, len(local))
	for _, v := range local {
		overrides[variableScope{v.Name, v.EnvironmentID}] = true
	}
	variables := make(
		[]db.ReleaseVariable,
		0,
		len(local)+len(inherited.Variables),
	)
	for _, variable := range inherited.Variables {
		if !overrides[variableScope{variable.Name, variable.EnvironmentID}] {
			variables = append(variables, db.ReleaseVariable{
				ReleaseID:     releaseID,
				Name:          variable.Name,
				Value:         variable.Value,
				EnvironmentID: variable.EnvironmentID,
				Secret:        variable.Secret,
			})
		}
	}
	variables = append(variables, local...)
	for i := range variables {
		variables[i].ID = int64(i + 1)
		if variables[i].Name == containerenv.StageVariable ||
			variables[i].Name == containerenv.ApprovedVariable {
			return nil, containerenv.ErrReserved
		}
	}
	return variables, nil
}
