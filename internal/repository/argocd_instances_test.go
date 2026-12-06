package repository

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"durpdeploy/internal/argocd"
	"durpdeploy/internal/argocd/argocdtest"
	"durpdeploy/internal/db"
	"github.com/stretchr/testify/require"
)

func TestArgoInstanceCatalog(t *testing.T) {
	forEachDeploymentCreationEngine(t, func(t *testing.T, name string) {
		repo := rotationTestRepository(t, name)
		ctx := t.Context()
		upstream := argocdtest.New(t)
		instance := createCatalogTestInstance(t, repo, "primary", upstream)
		other := createCatalogTestInstance(t, repo, "other", argocdtest.New(t))
		detail, err := repo.ArgoInstance(ctx, instance.ID)
		require.NoError(t, err)
		require.Len(t, detail.Credentials, 1)
		credential := detail.Credentials[0]
		require.Empty(t, credential.TokenCiphertext)
		stored, err := repo.Queries.GetArgoInstanceCredential(
			ctx,
			credential.ID,
		)
		require.NoError(t, err)
		require.NotContains(t, stored.TokenCiphertext, argocdtest.Token)

		input := ArgoInstanceGrantInput{
			ProjectID: 1, EnvironmentID: 1, CredentialID: credential.ID,
			Application: catalogTestApplication(),
		}
		input.Application.Destination.Name = ""
		input.Application.Destination.Server = "https://kubernetes.default.svc"
		_, err = repo.CreateArgoInstanceGrant(ctx, other.ID, input)
		require.ErrorIs(t, err, ErrArgoInstanceAccess)
		grant, err := repo.CreateArgoInstanceGrant(ctx, instance.ID, input)
		require.NoError(t, err)
		require.Equal(t, input.Application, grant.Application)
		checkArgoCatalogScope(t, repo, grant)
		require.ErrorIs(t, repo.DeleteArgoInstanceGrant(
			ctx, other.ID, grant.ID,
		), sql.ErrNoRows)

		checkArgoCatalogRotation(t, repo, grant, upstream.ReplacementToken)
		require.NoError(t, repo.DeleteArgoInstance(ctx, instance.ID))
		_, err = repo.Queries.GetArgoInstanceGrant(ctx, grant.ID)
		require.ErrorIs(t, err, sql.ErrNoRows)
		_, err = repo.Queries.GetArgoInstanceCredential(ctx, credential.ID)
		require.ErrorIs(t, err, sql.ErrNoRows)
	})
}

func TestArgoNamedGrantCredentialRotation(t *testing.T) {
	forEachDeploymentCreationEngine(t, func(t *testing.T, name string) {
		ctx := t.Context()
		repo := rotationTestRepository(t, name)
		upstream := argocdtest.New(t)
		instance, err := repo.CreateArgoInstance(ctx, ArgoInstanceInput{
			Name: "named cluster", URL: upstream.Config.URL, CA: upstream.Config.CA,
			Token: upstream.Config.Token,
		})
		require.NoError(t, err)
		detail, err := repo.ArgoInstance(ctx, instance.ID)
		require.NoError(t, err)
		require.Len(t, detail.Credentials, 1)
		credentialID := detail.Credentials[0].ID
		input := ArgoInstanceGrantInput{
			ProjectID: 1, EnvironmentID: 1, CredentialID: credentialID,
			Application: catalogTestApplication(),
		}
		started, resume := upstream.PauseNextClusterGet(t)
		result := make(chan error, 1)
		go func() {
			_, err := repo.CreateArgoInstanceGrant(ctx, instance.ID, input)
			result <- err
		}()
		select {
		case <-started:
		case <-time.After(5 * time.Second):
			t.Fatal("grant creation did not reach ArgoCD")
		}
		require.NoError(t, repo.RotateArgoInstanceCredential(
			ctx, instance.ID, credentialID, upstream.Config.Token,
		))
		resume()
		select {
		case err := <-result:
			require.ErrorIs(t, err, ErrArgoInstanceCredentialChanged)
		case <-time.After(5 * time.Second):
			t.Fatal("grant creation did not finish")
		}
		grants, err := repo.ProjectArgoInstanceGrants(ctx, input.ProjectID)
		require.NoError(t, err)
		require.Empty(t, grants)
		_, err = repo.CreateArgoInstanceGrant(ctx, instance.ID, input)
		require.NoError(t, err)
	})
}

func createCatalogTestInstance(
	t *testing.T, repo *Repository, name string,
	upstream *argocdtest.Fixture,
) db.ArgocdInstance {
	t.Helper()
	instance, err := repo.CreateArgoInstance(t.Context(), ArgoInstanceInput{
		Name: name, URL: upstream.Config.URL + "/", CA: upstream.Config.CA,
		Token: upstream.Config.Token,
	})
	require.NoError(t, err)
	require.Equal(t, upstream.Config.URL, instance.Endpoint)
	return instance
}

func catalogTestApplication() argocd.Identity {
	return argocd.Identity{
		Name: "application", Namespace: "argocd", Project: "default",
		Destination: argocd.Destination{Name: "in-cluster", Namespace: "app"},
	}
}

func checkArgoCatalogScope(
	t *testing.T, repo *Repository, grant ArgoInstanceGrant,
) {
	t.Helper()
	ctx := t.Context()
	// Scope checks run before decrypting a credential.
	withoutSecrets := New(repo.DB)
	for _, scope := range []struct{ project, environment int64 }{{2, 1}, {1, 2}} {
		_, _, err := withoutSecrets.argoInstanceGrantConfig(
			ctx, repo.Queries, scope.project, scope.environment, grant.ID,
		)
		require.ErrorIs(t, err, ErrArgoInstanceAccess)
	}
	grants, err := repo.ProjectArgoInstanceGrants(ctx, 1)
	require.NoError(t, err)
	require.Equal(t, []ArgoInstanceGrant{grant}, grants)
	grants, err = repo.ProjectArgoInstanceGrants(ctx, 2)
	require.NoError(t, err)
	require.Empty(t, grants)
}

func checkArgoCatalogRotation(
	t *testing.T, repo *Repository, grant ArgoInstanceGrant,
	replacement string,
) {
	t.Helper()
	ctx := t.Context()
	_, before, err := repo.argoInstanceGrantConfig(
		ctx,
		repo.Queries,
		1,
		1,
		grant.ID,
	)
	require.NoError(t, err)
	require.Equal(t, argocdtest.Token, before.Token)
	require.ErrorIs(t, repo.RotateArgoInstanceCredential(
		ctx, grant.InstanceID, grant.CredentialID, "",
	), argocd.ErrInvalid)
	require.NoError(t, repo.RotateArgoInstanceCredential(
		ctx, grant.InstanceID, grant.CredentialID, replacement,
	))
	require.NoError(
		t,
		repo.RenameArgoInstance(ctx, grant.InstanceID, "renamed"),
	)
	updated, after, err := repo.argoInstanceGrantConfig(
		ctx, repo.Queries, 1, 1, grant.ID,
	)
	require.NoError(t, err)
	require.Equal(t, replacement, after.Token)
	require.Equal(t, before.Key(), after.Key())
	require.Equal(t, "renamed", updated.InstanceName)
	detail, err := repo.ArgoInstance(ctx, grant.InstanceID)
	require.NoError(t, err)
	require.Len(t, detail.Credentials, 1)
	require.Empty(t, detail.Credentials[0].TokenCiphertext)
}

func TestArgoInstanceMigration(t *testing.T) {
	forEachDeploymentCreationEngine(t, func(t *testing.T, name string) {
		repo := rotationTestRepository(t, name)
		ctx := t.Context()
		base := argocdtest.New(t).Config
		base.URL = "https://argocd.example/control"
		configs := []argocd.Config{base, base, base}
		configs[1].Token = "another-token"
		configs[2].CA += "\n"
		original := make([]db.ArgocdConnection, 0, len(configs))
		for i, config := range configs {
			environmentID := int64(1)
			if i != 0 {
				environment, err := repo.Queries.CreateEnvironment(
					ctx,
					db.CreateEnvironmentParams{
						Name: fmt.Sprintf("argocd-%d", i),
					},
				)
				require.NoError(t, err)
				environmentID = environment.ID
			}
			original = append(original, seedLegacyArgoTarget(
				t, repo, environmentID, config,
			))
		}
		require.NoError(t, repo.MigrateArgoInstances(ctx))
		checkArgoInstanceMigration(t, repo, original, configs)
		later, err := repo.Queries.CreateEnvironment(
			ctx, db.CreateEnvironmentParams{Name: "later-inline-target"},
		)
		require.NoError(t, err)
		legacy := seedLegacyArgoTarget(t, repo, later.ID, base)
		require.NoError(t, repo.MigrateArgoInstances(ctx))
		got, row, err := repo.ArgoConfig(ctx, 1, later.ID)
		require.NoError(t, err)
		require.Equal(t, base, got)
		require.Equal(t, legacy, row)
		instances, err := repo.ArgoInstances(ctx)
		require.NoError(t, err)
		require.Len(t, instances, 2)
		grants, err := repo.ProjectArgoInstanceGrants(ctx, 1)
		require.NoError(t, err)
		require.Len(t, grants, 3)
	})
}

func TestArgoInstanceMigrationRollback(t *testing.T) {
	repo := rotationTestRepository(t, "SQLite")
	ctx := t.Context()
	config := argoInstanceValidationConfig()
	config.Application = "application"
	original := seedLegacyArgoTarget(t, repo, 1, config)
	environment, err := repo.Queries.CreateEnvironment(
		ctx, db.CreateEnvironmentParams{Name: "corrupt-target"},
	)
	require.NoError(t, err)
	require.NoError(t, repo.Queries.CreateArgoConnection(
		ctx, db.CreateArgoConnectionParams{
			ProjectID: 1, EnvironmentID: environment.ID,
			ConfigCiphertext: "invalid", IdentityJson: original.IdentityJson,
		},
	))
	require.Error(t, repo.MigrateArgoInstances(ctx))
	instances, err := repo.ArgoInstances(ctx)
	require.NoError(t, err)
	require.Empty(t, instances)
	row, err := repo.Queries.GetArgoConnectionForEnvironment(
		ctx, argoTargetKey{ProjectID: 1, EnvironmentID: 1},
	)
	require.NoError(t, err)
	require.Equal(t, original, row)
}

func TestArgoInstanceDeleteRejectsBoundWithoutForeignKeys(t *testing.T) {
	for _, mode := range []string{"instance", "grant"} {
		t.Run(
			mode,
			func(t *testing.T) { checkArgoRetirementWithoutForeignKeys(t, mode) },
		)
	}
}

func checkArgoRetirementWithoutForeignKeys(t *testing.T, mode string) {
	t.Helper()
	repo := rotationTestRepository(t, "SQLite")
	ctx := t.Context()
	config := argoInstanceValidationConfig()
	config.Application = "application"
	seedLegacyArgoTarget(t, repo, 1, config)
	require.NoError(t, repo.MigrateArgoInstances(ctx))
	binding, err := repo.Queries.GetArgoInstanceBinding(
		ctx,
		db.GetArgoInstanceBindingParams{ProjectID: 1, EnvironmentID: 1},
	)
	require.NoError(t, err)
	grant, err := repo.Queries.GetArgoInstanceGrant(ctx, binding.GrantID)
	require.NoError(t, err)

	repo.DB.SetMaxOpenConns(1)
	_, err = repo.DB.ExecContext(ctx, "PRAGMA foreign_keys = OFF")
	require.NoError(t, err)
	var enabled int
	require.NoError(
		t,
		repo.DB.QueryRowContext(ctx, "PRAGMA foreign_keys").Scan(&enabled),
	)
	require.Zero(t, enabled)
	require.NoError(
		t,
		repo.Queries.CreateArgoPackageConfig(
			ctx,
			db.CreateArgoPackageConfigParams{
				ProjectID: 1, EnvironmentID: 1, ManifestPath: ".", OwnerKey: "test-owner",
			},
		),
	)
	require.ErrorIs(
		t,
		repo.DeleteArgoInstance(ctx, grant.InstanceID),
		ErrArgoInstanceInUse,
	)
	require.ErrorIs(t, repo.DeleteEnvironment(ctx, 1), ErrEnvironmentReferenced)
	require.ErrorIs(
		t,
		repo.DeleteArgoInstanceGrant(ctx, grant.InstanceID, grant.ID),
		ErrArgoInstanceInUse,
	)
	require.NoError(t, repo.RemoveArgoConnection(ctx, 1, 1, 1))
	_, err = repo.Queries.GetArgoInstanceBinding(
		ctx,
		db.GetArgoInstanceBindingParams{ProjectID: 1, EnvironmentID: 1},
	)
	require.ErrorIs(t, err, sql.ErrNoRows)
	_, err = repo.Queries.GetArgoPackageConfig(
		ctx,
		db.GetArgoPackageConfigParams{ProjectID: 1, EnvironmentID: 1},
	)
	require.ErrorIs(t, err, sql.ErrNoRows)

	// An earlier unlink with foreign keys off could have left this row.
	require.NoError(
		t,
		repo.Queries.CreateArgoInstanceBinding(
			ctx,
			db.CreateArgoInstanceBindingParams(binding),
		),
	)
	_, err = repo.DB.ExecContext(ctx, "PRAGMA foreign_keys = ON")
	require.NoError(t, err)
	if mode == "grant" {
		require.NoError(
			t,
			repo.DeleteArgoInstanceGrant(ctx, grant.InstanceID, grant.ID),
		)
	} else {
		require.NoError(t, repo.DeleteArgoInstance(ctx, grant.InstanceID))
	}
	_, err = repo.Queries.GetArgoInstanceGrant(ctx, binding.GrantID)
	require.ErrorIs(t, err, sql.ErrNoRows)
	_, err = repo.Queries.GetArgoInstanceBinding(
		ctx,
		db.GetArgoInstanceBindingParams{ProjectID: 1, EnvironmentID: 1},
	)
	require.ErrorIs(t, err, sql.ErrNoRows)
}

func seedLegacyArgoTarget(
	t *testing.T, repo *Repository, environmentID int64, config argocd.Config,
) db.ArgocdConnection {
	t.Helper()
	ctx := t.Context()
	identity := catalogTestApplication()
	identity.Name, identity.Project = config.Application, config.Project
	identity.Namespace, identity.UID = config.AppNamespace, "saved-app-uid"
	encoded, err := json.Marshal(identity)
	require.NoError(t, err)
	ciphertext, err := repo.encryptArgoConfig(config)
	require.NoError(t, err)
	err = repo.Queries.CreateArgoConnection(ctx, db.CreateArgoConnectionParams{
		ProjectID: 1, EnvironmentID: environmentID, ConfigCiphertext: ciphertext,
		IdentityJson: string(encoded), UpdatedAt: 123,
	})
	require.NoError(t, err)
	row, err := repo.Queries.GetArgoConnectionForEnvironment(ctx, argoTargetKey{
		ProjectID: 1, EnvironmentID: environmentID,
	})
	require.NoError(t, err)
	return row
}

func checkArgoInstanceMigration(
	t *testing.T, repo *Repository, original []db.ArgocdConnection,
	configs []argocd.Config,
) {
	t.Helper()
	ctx := t.Context()
	instances := make([]string, 0, len(original))
	credentials := map[string]bool{}
	for i, old := range original {
		binding, err := repo.Queries.GetArgoInstanceBinding(
			ctx, db.GetArgoInstanceBindingParams{
				ProjectID: old.ProjectID, EnvironmentID: old.EnvironmentID,
			},
		)
		require.NoError(t, err)
		grant, config, err := repo.argoInstanceGrantConfig(
			ctx,
			repo.Queries,
			old.ProjectID,
			old.EnvironmentID,
			binding.GrantID,
		)
		require.NoError(t, err)
		require.Equal(t, configs[i], config)
		require.Empty(t, grant.Application.UID)
		require.False(t, credentials[grant.CredentialID])
		credentials[grant.CredentialID] = true
		instances = append(instances, grant.InstanceID)
		require.ErrorIs(t, repo.DeleteArgoInstanceGrant(
			ctx, grant.InstanceID, grant.ID,
		), ErrArgoInstanceInUse)
		require.ErrorIs(t, repo.DeleteArgoInstance(ctx, grant.InstanceID),
			ErrArgoInstanceInUse)
		row, err := repo.Queries.GetArgoConnectionForEnvironment(
			ctx,
			argoTargetKey{
				ProjectID:     old.ProjectID,
				EnvironmentID: old.EnvironmentID,
			},
		)
		require.NoError(t, err)
		marker, err := repo.secrets.Decrypt(row.ConfigCiphertext)
		require.NoError(t, err)
		var empty argocd.Config
		require.NoError(t, json.Unmarshal([]byte(marker), &empty))
		require.Equal(t, argocd.Config{}, empty)
		old.ConfigCiphertext = row.ConfigCiphertext
		require.Equal(t, old, row)
	}
	require.Equal(t, instances[0], instances[1])
	require.NotEqual(t, instances[0], instances[2])
}
