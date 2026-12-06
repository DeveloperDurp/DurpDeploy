package repository

import (
	"encoding/json"
	"strings"
	"testing"

	"durpdeploy/internal/argocd"
	"durpdeploy/internal/argocd/argocdtest"
	"durpdeploy/internal/secret"
)

func TestArgoPackageConfigurationAcrossDatabases(t *testing.T) {
	forEachDeploymentCreationEngine(t, testArgoPackageConfiguration)
}

func testArgoPackageConfiguration(t *testing.T, name string) {
	t.Setenv("DURPDEPLOY_URL", "https://deploy.example")
	repo, _ := openDeploymentCreationEngine(
		t,
		newDeploymentCreationEngine(t, name),
	)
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
