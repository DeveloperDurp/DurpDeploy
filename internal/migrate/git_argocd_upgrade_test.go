package migrate

import (
	"database/sql"
	"testing"

	"durpdeploy/internal/db"
	"durpdeploy/internal/testutil"

	"github.com/pressly/goose/v3"
	"github.com/stretchr/testify/require"
)

func TestProjectGitArgoCDUpgradeAndRollbackGuard(t *testing.T) {
	forEachRemoteClaimDatabase(
		t, func(t *testing.T, fixture remoteClaimTestDB) {
			fixture.baselineVersion = 92
			if fixture.gooseDialect == "mssql" {
				fixture.baselineVersion = 77
			}
			baseline := fixture.openBaseline(t)
			ctx := t.Context()

			_, err := baseline.ExecContext(
				ctx,
				"INSERT INTO projects (name) VALUES ('Argo Git Upgrade')",
			)
			require.NoError(t, err)
			_, err = baseline.ExecContext(
				ctx,
				"INSERT INTO environments (name) VALUES ('dev')",
			)
			require.NoError(t, err)
			_, err = baseline.ExecContext(
				ctx,
				`INSERT INTO releases (project_id, version, steps_json)
				 VALUES (1, '1.0.0', '[]')`,
			)
			require.NoError(t, err)
			_, err = baseline.ExecContext(
				ctx,
				`INSERT INTO argocd_connections
				 (project_id, environment_id, config_ciphertext, identity_json, revision, updated_at)
				 VALUES (1, 1, 'enc-cfg', '{}', 1, 100)`,
			)
			require.NoError(t, err)
			_, err = baseline.ExecContext(
				ctx,
				`INSERT INTO argocd_package_configs
				 (project_id, environment_id, manifest_path, owner_key, active_bundle_id)
				 VALUES (1, 1, 'legacy', 'own', '')`,
			)
			require.NoError(t, err)
			_, err = baseline.ExecContext(
				ctx,
				`INSERT INTO argocd_package_sources
				 (project_id, environment_id, source_key, source_url, credential_ciphertext, credential_hash)
				 VALUES (1, 1, 'src-key-1', 'https://dd.example/argocd/sources/src-key-1', 'enc', 'hash')`,
			)
			require.NoError(t, err)
			_, err = baseline.ExecContext(
				ctx,
				`INSERT INTO package_repositories
				 (project_id, name, url_template, auth_type, credential)
				 VALUES (1, 'zip-repo', 'https://pkg.example/{version}.zip', 'noauth', '')`,
			)
			require.NoError(t, err)
			_, err = baseline.ExecContext(
				ctx,
				`INSERT INTO argocd_package_bundles
				 (id, project_id, release_id, connection_revision, environment_id, environment_name,
				  config_key, settings_key, owner_key, source_key, artifact_repository_id, artifact_key,
				  artifact_url, artifact_version, artifact_sha256, artifact_size, chart_name, chart_version,
				  chart_sha256, chart_ciphertext, inventory_json, before_json, definition_json, fingerprint, created_at)
				 VALUES ('zip-bundle', 1, 1, 1, 1, 'dev', 'cfg', 'set', 'own', 'src-key-1', 1, 'key',
				  'https://pkg.example/1.0.0.zip', '1.0.0', 'sha', 10, 'dd-1', '0.0.0-sha1', 'csha',
				  'cipher', '[]', '{}', '{}', 'fp', 100)`,
			)
			require.NoError(t, err)
			_, err = baseline.ExecContext(
				ctx,
				`INSERT INTO project_git_steps
				 (project_id, generation, source_json, next_check_at, checked_at, pending_sha, pending_steps, applied_sha, applied_steps_revision)
				 VALUES (1, 'pre-gen', '{"repository_url":"https://git.example/repo.git","branch":"main"}', 999999, 100, '1111111111111111111111111111111111111111', '[]', '2222222222222222222222222222222222222222', 'steps-rev-1')`,
			)
			require.NoError(t, err)
			require.NoError(t, baseline.Close())

			upgraded, err := Run(fixture.dsn)
			require.NoError(t, err)
			t.Cleanup(func() { testutil.Close(t, upgraded) })

			q := db.New(upgraded)
			// Upgrade must invalidate the old pending cache so an existing
			// argocd.yaml at the branch tip is discovered on next poll.
			upgradedGit, err := q.GetProjectGitSteps(ctx, 1)
			require.NoError(t, err)
			require.Empty(t, upgradedGit.PendingSha)
			require.Empty(t, upgradedGit.PendingSteps)
			require.Equal(t, int64(0), upgradedGit.NextCheckAt)
			require.Equal(
				t,
				"2222222222222222222222222222222222222222",
				upgradedGit.AppliedSha,
			)

			zipBundle, err := q.GetArgoPackageBundle(ctx, "zip-bundle")
			require.NoError(t, err)
			require.True(t, zipBundle.ArtifactRepositoryID.Valid)
			require.Equal(t, int64(1), zipBundle.ArtifactRepositoryID.Int64)
			require.Empty(t, zipBundle.GitCommitSha)

			require.NoError(
				t,
				q.SetAppliedProjectGitSHA(ctx, db.SetAppliedProjectGitSHAParams{
					ProjectID:               1,
					AppliedSha:              "0123456789abcdef0123456789abcdef01234567",
					AppliedSourceJson:       `{"repository_url":"https://git.example/repo.git","branch":"main"}`,
					AppliedArgocdRevision:   "rev-1",
					AppliedArgocdSourceJson: `{"repository_url":"https://git.example/repo.git","branch":"main"}`,
					AppliedArgocdSnapshot:   "enc-snap",
				}),
			)
			require.NoError(
				t,
				q.SaveProjectGitCheck(ctx, db.SaveProjectGitCheckParams{
					ProjectID:             1,
					Generation:            "pre-gen",
					NextCheckAt:           0,
					CheckedAt:             250,
					PendingSha:            "3333333333333333333333333333333333333333",
					PendingSteps:          "",
					PendingArgocdSnapshot: "enc-pending",
					LastError:             "",
				}),
			)
			require.NoError(
				t,
				q.CreateReleaseArgoGitSnapshot(
					ctx,
					db.CreateReleaseArgoGitSnapshotParams{
						ReleaseID:         1,
						ProjectID:         1,
						RepositoryUrl:     "https://git.example/repo.git",
						Branch:            "main",
						Folder:            ".durpdeploy",
						CommitSha:         "0123456789abcdef0123456789abcdef01234567",
						WorkloadPath:      "workloads",
						ManifestPathsJson: `{"default":".","targets":{"dev":"."}}`,
						ArchiveSha256:     "abc",
						ArchiveSize:       42,
						ArchiveCiphertext: "enc-zip",
						CreatedAt:         200,
					},
				),
			)
			// Simulate a Git import changing manifest_path from legacy -> overlays/dev.
			require.NoError(
				t,
				q.UpdateArgoPackageManifestPath(
					ctx,
					db.UpdateArgoPackageManifestPathParams{
						ManifestPath:  "overlays/dev",
						ProjectID:     1,
						EnvironmentID: 1,
					},
				),
			)

			// Insert a Git-backed ArgoCD bundle (NULL artifact_repository_id).
			require.NoError(
				t,
				q.CreateArgoPackageBundle(ctx, db.CreateArgoPackageBundleParams{
					ID:                   "git-bundle",
					ProjectID:            1,
					ReleaseID:            1,
					ConnectionRevision:   1,
					EnvironmentID:        1,
					EnvironmentName:      "dev",
					ConfigKey:            "cfg",
					SettingsKey:          "set",
					OwnerKey:             "own",
					SourceKey:            "src-key-1",
					ArtifactRepositoryID: sql.NullInt64{},
					ArtifactKey:          "git",
					ArtifactUrl:          "https://git.example/repo.git",
					ArtifactVersion:      "1.0.0",
					ArtifactSha256:       "abc",
					ArtifactSize:         42,
					GitCommitSha:         "0123456789abcdef0123456789abcdef01234567",
					ChartName:            "dd-1",
					ChartVersion:         "0.0.0-sha2",
					ChartSha256:          "csha2",
					ChartCiphertext:      "cipher2",
					InventoryJson:        "[]",
					BeforeJson:           "{}",
					DefinitionJson:       "{}",
					Fingerprint:          "fp2",
					CreatedAt:            200,
				}),
			)

			// Downgrade must fail while Git-backed bundle exists.
			require.Error(t, goose.DownTo(
				upgraded, ".", fixture.baselineVersion,
			))

			// Remove only the Git-backed bundle; downgrade must STILL fail while
			// a Git-backed release snapshot exists.
			_, err = upgraded.ExecContext(
				ctx,
				"DELETE FROM argocd_package_bundles WHERE id = 'git-bundle'",
			)
			require.NoError(t, err)
			require.Error(t, goose.DownTo(
				upgraded, ".", fixture.baselineVersion,
			))

			// Remove the release snapshot too and verify clean downgrade
			// preserves the ZIP bundle and restores manifest_path.
			_, err = upgraded.ExecContext(
				ctx,
				"DELETE FROM release_argocd_git_snapshots",
			)
			require.NoError(t, err)
			require.NoError(t, goose.DownTo(
				upgraded, ".", fixture.baselineVersion,
			))
			var retained string
			require.NoError(t, upgraded.QueryRowContext(
				ctx,
				"SELECT id FROM argocd_package_bundles WHERE id = 'zip-bundle'",
			).Scan(&retained))
			require.Equal(t, "zip-bundle", retained)
			var restoredPath string
			require.NoError(t, upgraded.QueryRowContext(
				ctx,
				"SELECT manifest_path FROM argocd_package_configs WHERE project_id = 1 AND environment_id = 1",
			).Scan(&restoredPath))
			require.Equal(t, "legacy", restoredPath)
			var downPending, downApplied string
			require.NoError(t, upgraded.QueryRowContext(
				ctx,
				"SELECT pending_sha, applied_sha FROM project_git_steps WHERE project_id = 1",
			).Scan(&downPending, &downApplied))
			require.Empty(t, downPending)
			require.Empty(t, downApplied)
		},
	)
}
