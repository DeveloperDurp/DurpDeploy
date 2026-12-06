package repository

import (
	"database/sql"
	"errors"
	"testing"

	"durpdeploy/internal/argocd"
	"durpdeploy/internal/db"
)

func TestVariableHelmPathAcrossDatabases(t *testing.T) {
	forEachDeploymentCreationEngine(t, func(t *testing.T, name string) {
		repo, _ := openDeploymentCreationEngine(
			t, newDeploymentCreationEngine(t, name),
		)
		ctx := t.Context()
		const path = "image.tag"
		value := sql.NullString{String: "1.2.3", Valid: true}
		variable, err := repo.CreateVariable(ctx, db.CreateVariableParams{
			ProjectID: 1, Name: "IMAGE_TAG", Value: value,
		})
		if err != nil {
			t.Fatal(err)
		}
		// Reproduce a separate path stored by the earlier demo.
		_, err = repo.DB.ExecContext(
			ctx,
			"UPDATE variables SET helm_path = ? WHERE id = ?",
			path,
			variable.ID,
		)
		if err != nil {
			t.Fatal(err)
		}
		renamed, err := repo.UpdateVariable(ctx, db.UpdateVariableParams{
			ID: variable.ID, Name: "image_tag", Value: value,
		})
		if err != nil || renamed.Name != "image_tag" || renamed.HelmPath != "" {
			t.Fatalf("case-only rename = %+v, error = %v", renamed, err)
		}
		named, err := repo.UpdateVariable(ctx, db.UpdateVariableParams{
			ID: variable.ID, Name: path, Value: value,
		})
		if err != nil || named.Name != path || named.HelmPath != "" ||
			named.Value != value {
			t.Fatalf("path rename = %+v, error = %v", named, err)
		}
		_, err = repo.UpdateVariableKeepValue(
			ctx, db.UpdateVariableKeepValueParams{
				ID: variable.ID, Name: path, Secret: 1,
			},
		)
		if !errors.Is(err, argocd.ErrHelmValueMapping) {
			t.Fatalf("secret path error = %v", err)
		}
	})
}
