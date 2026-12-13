package main

import (
	"context"
	"database/sql"
	"fmt"

	"durpdeploy/internal/db"
)

func rotateProjectVariables(
	ctx context.Context,
	q *db.Queries,
	rotation secretKeyRotation,
) (int, error) {
	vars, err := q.ListAllVariables(ctx)
	if err != nil {
		return 0, fmt.Errorf("list variables: %w", err)
	}
	for _, v := range vars {
		value, changed, err := rotateLegacyVariableValue(
			v.Value,
			fmt.Sprintf("variable %d", v.ID),
			rotation,
		)
		if err != nil {
			return 0, err
		}
		if !changed {
			continue
		}
		if err := q.UpdateVariableValue(
			ctx,
			db.UpdateVariableValueParams{
				Value: value,
				ID:    v.ID,
			},
		); err != nil {
			return 0, fmt.Errorf("update variable %d: %w", v.ID, err)
		}
	}
	return len(vars), nil
}

func rotateReleaseVariables(
	ctx context.Context,
	q *db.Queries,
	rotation secretKeyRotation,
) (int, error) {
	relVars, err := q.ListAllReleaseVariables(ctx)
	if err != nil {
		return 0, fmt.Errorf("list release variables: %w", err)
	}
	for _, v := range relVars {
		value, changed, err := rotateLegacyVariableValue(
			v.Value,
			fmt.Sprintf("release variable %d", v.ID),
			rotation,
		)
		if err != nil {
			return 0, err
		}
		if !changed {
			continue
		}
		if err := q.UpdateReleaseVariableValue(
			ctx,
			db.UpdateReleaseVariableValueParams{
				Value: value,
				ID:    v.ID,
			},
		); err != nil {
			return 0, fmt.Errorf("update release variable %d: %w", v.ID, err)
		}
	}
	return len(relVars), nil
}

func rotateLegacyVariableValue(
	value sql.NullString,
	rowLabel string,
	rotation secretKeyRotation,
) (sql.NullString, bool, error) {
	if !value.Valid || value.String == "" {
		return value, false, nil
	}
	plain := value.String
	if !rotation.plaintext {
		var err error
		plain, err = rotation.oldBox.Decrypt(value.String)
		if err != nil {
			return sql.NullString{}, false, fmt.Errorf(
				"decrypt %s: %w",
				rowLabel,
				err,
			)
		}
	}
	reenc, err := rotation.newBox.Encrypt(plain)
	if err != nil {
		return sql.NullString{}, false, fmt.Errorf(
			"encrypt %s: %w",
			rowLabel,
			err,
		)
	}
	return sql.NullString{String: reenc, Valid: true}, true, nil
}
