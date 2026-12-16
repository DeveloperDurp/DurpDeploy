package repository

import (
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"durpdeploy/internal/argocd"
	"durpdeploy/internal/argocd/argocdtest"
	"durpdeploy/internal/artifact"
	"durpdeploy/internal/config"
	"durpdeploy/internal/db"
	"durpdeploy/internal/secret"
)

func TestArgoPackageConfigurationAcrossDatabases(t *testing.T) {
	forEachDeploymentCreationEngine(t, testArgoPackageConfiguration)
}

func testArgoPackageConfiguration(t *testing.T, name string) {
	original, _ := openDeploymentCreationEngine(
		t,
		newDeploymentCreationEngine(t, name),
	)
	cfg, err := config.LoadWithLookup(func(key string) (string, bool) {
		if key == "DURPDEPLOY_URL" {
			return "https://deploy.example", true
		}
		return "", false
	})
	if err != nil {
		t.Fatal(err)
	}
	repo := NewConfigured(original.DB, cfg)
	box, err := secret.NewBox(make([]byte, 32))
	if err != nil {
		t.Fatal(err)
	}
	repo.SetSecretBox(box)
	upstream := argocdtest.NewManaged(t)
	input := ArgoPackageInput{
		Config:        upstream.Config,
		EnvironmentID: 1,
		ManifestPath:  "manifests",
		Destination: argocd.Destination{
			Server:    "https://kubernetes.default.svc",
			Namespace: "application-dev",
		},
	}
	settings, err := repo.SaveArgoPackageSettings(t.Context(), 1, input)
	if err != nil {
		t.Fatal(err)
	}
	if settings.Connection.Revision != 1 ||
		settings.Connection.SourceMode != "package" ||
		settings.Connection.Application.UID != "" {
		t.Fatal("invalid initial package configuration")
	}
	source, err := repo.Queries.GetArgoPackageSource(t.Context(), 1)
	if err != nil {
		t.Fatal(err)
	}
	password, err := repo.ArgoSourcePassword(source)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(source.CredentialCiphertext, password) {
		t.Fatal("unencrypted source credential")
	}
	if _, err := repo.AuthorizeArgoSource(t.Context(), source.SourceKey, "dd-"+source.SourceKey, password); err != nil {
		t.Fatal(err)
	}
	if _, err := repo.AuthorizeArgoSource(t.Context(), source.SourceKey, "dd-"+source.SourceKey, "invalid"); err == nil {
		t.Fatal("accepted wrong source credential")
	}
	encoded, _ := json.Marshal(settings)
	if strings.Contains(string(encoded), argocdtest.Token) ||
		strings.Contains(string(encoded), password) {
		t.Fatal("configuration exposed credentials")
	}
	input.Revision = 1
	input.Token = ""
	updated, err := repo.SaveArgoPackageSettings(t.Context(), 1, input)
	if err != nil {
		t.Fatal(err)
	}
	if updated.Connection.Revision != 2 {
		t.Fatal("configuration revision did not advance")
	}
	if err := repo.RemoveArgoConnection(t.Context(), 1, 2); err != nil {
		t.Fatal(err)
	}
	if _, err := repo.AuthorizeArgoSource(t.Context(), source.SourceKey, "dd-"+source.SourceKey, password); err != nil {
		t.Fatal("unlink revoked retained source access")
	}
	if err := repo.DeleteProject(t.Context(), 1); err != nil {
		t.Fatal(err)
	}
	if _, err := repo.AuthorizeArgoSource(t.Context(), source.SourceKey, "dd-"+source.SourceKey, password); err == nil {
		t.Fatal("deleted unused project kept a source credential")
	}
}

func TestArgoPackagePreUpgradeSettingsKeyCompatible(t *testing.T) {
	t.Setenv("DURPDEPLOY_URL", "https://deploy.example")
	repo, _ := openDeploymentCreationEngine(
		t,
		newDeploymentCreationEngine(t, "SQLite"),
	)
	box, err := secret.NewBox(make([]byte, 32))
	if err != nil {
		t.Fatal(err)
	}
	repo.SetSecretBox(box)
	upstream := argocdtest.NewManaged(t)
	settings, err := repo.SaveArgoPackageSettings(
		t.Context(),
		1,
		ArgoPackageInput{
			Config:        upstream.Config,
			EnvironmentID: 1,
			ManifestPath:  "manifests",
			Destination: argocd.Destination{
				Server:    "https://kubernetes.default.svc",
				Namespace: "application-dev",
			},
		},
	)
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := repo.Queries.GetArgoPackageConfig(
		t.Context(),
		db.GetArgoPackageConfigParams{ProjectID: 1, EnvironmentID: 1},
	)
	if err != nil {
		t.Fatal(err)
	}
	identity := settings.Connection.Application
	identity.UID = ""
	legacyEncoded, _ := json.Marshal(
		[]any{cfg.OwnerKey, cfg.ManifestPath, int64(1), identity},
	)
	legacyKey := argocd.Digest(legacyEncoded)
	if settings.SettingsKey != legacyKey {
		t.Fatalf(
			"settings_key = %q, want pre-upgrade key %q",
			settings.SettingsKey,
			legacyKey,
		)
	}

	// Seed a pre-upgrade ZIP bundle using legacyKey and verify ArgoPackageReview accepts it.
	pkgRepo, err := repo.SaveProjectPackageRepository(
		t.Context(),
		1,
		artifact.Repository{
			URLTemplate: "https://pkg.example/{version}.zip",
			AuthType:    "noauth",
		},
	)
	if err != nil {
		t.Fatal(err)
	}
	rel, err := repo.Queries.CreateRelease(
		t.Context(),
		db.CreateReleaseParams{
			ProjectID: 1,
			Version:   "1.0.0",
			StepsJson: "[]",
		},
	)
	if err != nil {
		t.Fatal(err)
	}
	if err := repo.Queries.CreateReleaseArtifact(
		t.Context(),
		db.CreateReleaseArtifactParams{
			ReleaseID:    rel.ID,
			RepositoryID: pkgRepo.ID,
			Url:          "https://pkg.example/1.0.0.zip",
			Version:      "1.0.0",
			Sha256:       strings.Repeat("a", 64),
			Size:         10,
		},
	); err != nil {
		t.Fatal(err)
	}
	conn, err := repo.Queries.GetArgoConnectionForEnvironment(
		t.Context(),
		db.GetArgoConnectionForEnvironmentParams{
			ProjectID:     1,
			EnvironmentID: 1,
		},
	)
	if err != nil {
		t.Fatal(err)
	}
	connCfg, err := repo.argoConnectionConfig(t.Context(), repo.Queries, conn)
	if err != nil {
		t.Fatal(err)
	}
	source, err := repo.Queries.GetArgoPackageSourceForEnvironment(
		t.Context(),
		db.GetArgoPackageSourceForEnvironmentParams{
			ProjectID:     1,
			EnvironmentID: 1,
		},
	)
	if err != nil {
		t.Fatal(err)
	}
	if err := repo.Queries.CreateArgoPackageBundle(
		t.Context(),
		db.CreateArgoPackageBundleParams{
			ID:                   "pre-upgrade-zip-plan",
			ProjectID:            1,
			ReleaseID:            rel.ID,
			ConnectionRevision:   conn.Revision,
			EnvironmentID:        1,
			EnvironmentName:      "Development",
			ConfigKey:            connCfg.Key(),
			SettingsKey:          legacyKey,
			OwnerKey:             cfg.OwnerKey,
			SourceKey:            source.SourceKey,
			ArtifactRepositoryID: sql.NullInt64{Int64: pkgRepo.ID, Valid: true},
			ArtifactKey:          "",
			ArtifactUrl:          "https://pkg.example/1.0.0.zip",
			ArtifactVersion:      "1.0.0",
			ArtifactSha256:       strings.Repeat("a", 64),
			ArtifactSize:         10,
			ChartName:            "dd-1",
			ChartVersion:         "0.0.0-sha1",
			ChartSha256:          strings.Repeat("b", 64),
			ChartCiphertext:      "cipher",
			InventoryJson:        "[]",
			BeforeJson:           "{}",
			DefinitionJson:       "{}",
			Fingerprint:          "fp-legacy",
			CreatedAt:            100,
		},
	); err != nil {
		t.Fatal(err)
	}
	plan, err := repo.ArgoPackageReview(
		t.Context(),
		settings,
		rel.ID,
		"pre-upgrade-zip-plan",
	)
	if err != nil {
		t.Fatalf("ArgoPackageReview rejected pre-upgrade ZIP plan: %v", err)
	}
	if plan.ID != "pre-upgrade-zip-plan" {
		t.Fatalf("unexpected plan ID %q", plan.ID)
	}

	// Once a refresh adds a Git snapshot to the release, both freezing a new
	// ZIP candidate and reviewing/admitting the existing ZIP bundle must fail
	// with argocd.ErrChanged so Git precedence cannot be bypassed.
	if err := repo.Queries.CreateReleaseArgoGitSnapshot(
		t.Context(),
		db.CreateReleaseArgoGitSnapshotParams{
			ReleaseID:         rel.ID,
			ProjectID:         1,
			RepositoryUrl:     "https://git.example/app.git",
			Branch:            "main",
			Folder:            ".durpdeploy",
			CommitSha:         strings.Repeat("c", 40),
			WorkloadPath:      "workloads",
			ManifestPathsJson: `{"targets":{"Development":"."}}`,
			SnapshotRevision:  "rev-1",
			ArchiveSha256:     strings.Repeat("d", 64),
			ArchiveSize:       10,
			ArchiveCiphertext: "cipher",
			CreatedAt:         200,
		},
	); err != nil {
		t.Fatal(err)
	}
	if _, err := repo.ArgoPackageReview(
		t.Context(),
		settings,
		rel.ID,
		"pre-upgrade-zip-plan",
	); !errors.Is(err, argocd.ErrChanged) {
		t.Fatalf(
			"ArgoPackageReview after Git snapshot = %v, want argocd.ErrChanged",
			err,
		)
	}
	freezeErr := repo.WithCreationTx(t.Context(), func(q *db.Queries) error {
		return freezeArgoPackageBundle(
			t.Context(),
			q,
			db.CreateArgoPackageBundleParams{
				ID:                 "concurrent-zip-plan",
				ProjectID:          1,
				ReleaseID:          rel.ID,
				ConnectionRevision: conn.Revision,
				EnvironmentID:      1,
				EnvironmentName:    "Development",
				ConfigKey:          connCfg.Key(),
				SettingsKey:        settings.SettingsKey,
				OwnerKey:           cfg.OwnerKey,
				SourceKey:          source.SourceKey,
				ArtifactRepositoryID: sql.NullInt64{
					Int64: pkgRepo.ID,
					Valid: true,
				},
				ArtifactKey:     "",
				ArtifactUrl:     "https://pkg.example/1.0.0.zip",
				ArtifactVersion: "1.0.0",
				ArtifactSha256:  strings.Repeat("a", 64),
				ArtifactSize:    10,
				ChartName:       "dd-1",
				ChartVersion:    "0.0.0-sha2",
				ChartSha256:     strings.Repeat("e", 64),
				ChartCiphertext: "cipher",
				InventoryJson:   "[]",
				BeforeJson:      "{}",
				DefinitionJson:  "{}",
				Fingerprint:     "fp-concurrent",
				CreatedAt:       201,
			},
		)
	})
	if !errors.Is(freezeErr, argocd.ErrChanged) {
		t.Fatalf(
			"freezeArgoPackageBundle after Git snapshot = %v, want argocd.ErrChanged",
			freezeErr,
		)
	}
}
