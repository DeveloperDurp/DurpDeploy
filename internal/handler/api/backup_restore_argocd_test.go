//go:build e2e && backuprestore && linux

package api_test

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"durpdeploy/internal/argocd/argocdtest"
	"durpdeploy/internal/db"
	"durpdeploy/internal/mssqldriver"
	"durpdeploy/internal/repository"
	"durpdeploy/internal/secret"
	"durpdeploy/internal/testutil"
)

type argoRestoreRows struct {
	connection db.ArgocdConnection
	source     db.ArgocdPackageSource
	bundle     db.ArgocdPackageBundle
	request    db.ArgocdSyncRequest
	operation  db.ArgocdPackageOperation
	gitSource  db.ProjectGitStep
}

type argoRestoreFixture struct {
	upstream      *argocdtest.Fixture
	packageURL    string
	changePackage func(string)
	projectID     int64
	deploymentID  int64
	rows          argoRestoreRows
	password      string
	chart         []byte
}

func newArgoRestoreFixture(
	t *testing.T,
	f *restoreFixture,
) *argoRestoreFixture {
	t.Helper()
	url, client, change, _ := artifactHTTPSFixture(t)
	request, err := http.NewRequestWithContext(t.Context(), "GET", url, nil)
	if err != nil {
		t.Fatal(err)
	}
	response, err := client.HTTP.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	testutil.Close(t, response.Body)
	if response.TLS == nil || len(response.TLS.PeerCertificates) == 0 {
		t.Fatal("package fixture did not provide its verified TLS certificate")
	}
	f.packageCA = filepath.Join(f.root, "package-ca.pem")
	certificate := pem.EncodeToMemory(&pem.Block{
		Type: "CERTIFICATE", Bytes: response.TLS.PeerCertificates[0].Raw,
	})
	if err := os.WriteFile(f.packageCA, certificate, 0600); err != nil {
		t.Fatal(err)
	}
	return &argoRestoreFixture{
		upstream: argocdtest.NewManaged(t), packageURL: url,
		changePackage: change,
	}
}

func (a *argoRestoreFixture) seed(t *testing.T, f *restoreFixture) {
	t.Helper()
	api := *f.api
	var project struct{ ID int64 }
	decodeStepLogTest(t, api.api(t, "POST", "/api/v1/projects",
		map[string]string{"name": "ArgoCD recovery"}, 201), &project)
	api.project.ID = project.ID
	a.projectID = api.project.ID
	api.upstream, api.changePackage = a.packageURL, a.changePackage
	setupArgoPackage(t, &api, a.upstream)
	// The offline Git source tests credential recovery after release creation.
	release := verificationRelease(t, &api, "package-recovery-1")
	api.api(t, "PUT", api.base()+"/steps/git-source", map[string]any{
		"repository_url": "https://git.example.invalid/team/argocd.git",
		"branch":         "main",
		"username":       "restore-git-user",
		"password":       "restore-git-token",
	}, 204)
	plan := prepareArgoPackage(t, &api, release.ID)
	var deployment db.Deployment
	decodeStepLogTest(t, api.api(t, "POST", api.base()+"/argocd/sync",
		argoPackageInput(plan), 201), &deployment)
	a.deploymentID = deployment.ID
	awaitStagingTerminal(t, &api,
		fmt.Sprintf("/api/v1/deployments/%d", deployment.ID), "succeeded")
	a.rows, a.password = a.read(t, f)
	if a.rows.bundle.Published != 1 || a.rows.request.State != "finished" {
		t.Fatal("backup fixture did not retain a published, completed package")
	}
	a.chart = argoSourceRequest(t, &api, a.rows.source,
		"/charts/"+a.rows.bundle.ChartName+"/"+
			a.rows.bundle.ChartVersion+".tgz", a.password, 200)
	t.Log(
		"populated ArgoCD connection, private source, immutable bundle, request, and operation before backup",
	)
}

func (a *argoRestoreFixture) read(
	t *testing.T,
	f *restoreFixture,
) (argoRestoreRows, string) {
	t.Helper()
	driver := "sqlite"
	switch f.backend {
	case restorePostgresBackend:
		driver = "pgx-qmark"
	case restoreMSSQLBackend:
		driver = mssqldriver.DriverName
	}
	connection := restoreOpen(t, driver, f.dsn)
	defer testutil.Close(t, connection)
	repo := repository.New(connection)
	encoded, err := os.ReadFile(f.key)
	if err != nil {
		t.Fatal(err)
	}
	key, err := base64.StdEncoding.DecodeString(
		strings.TrimSpace(string(encoded)),
	)
	if err != nil {
		t.Fatal(err)
	}
	box, err := secret.NewBox(key)
	if err != nil {
		t.Fatal(err)
	}
	repo.SetSecretBox(box)
	var rows argoRestoreRows
	rows.connection, err = repo.Queries.GetArgoConnection(
		t.Context(), a.projectID)
	if err != nil {
		t.Fatal(err)
	}
	rows.source, err = repo.Queries.GetArgoPackageSource(
		t.Context(), a.projectID)
	if err != nil {
		t.Fatal(err)
	}
	rows.operation, err = repo.Queries.GetArgoPackageOperation(
		t.Context(), a.deploymentID)
	if err != nil {
		t.Fatal(err)
	}
	rows.bundle, err = repo.Queries.GetArgoPackageBundle(
		t.Context(), rows.operation.BundleID)
	if err != nil {
		t.Fatal(err)
	}
	rows.request, err = repo.Queries.GetArgoSyncRequest(
		t.Context(), a.deploymentID)
	if err != nil {
		t.Fatal(err)
	}
	rows.gitSource, err = repo.Queries.GetProjectGitSteps(
		t.Context(), a.projectID)
	if err != nil {
		t.Fatal(err)
	}
	var storedGit repository.StoredGitStepSource
	if err := json.Unmarshal([]byte(rows.gitSource.SourceJson), &storedGit); err != nil {
		t.Fatal(err)
	}
	gitCred, err := repo.DecryptGitCredential(storedGit.EncryptedCredential)
	if err != nil {
		t.Fatal(err)
	}
	if gitCred.Username != "restore-git-user" ||
		gitCred.Password != "restore-git-token" {
		t.Fatal("restore changed decrypted Git source credentials")
	}
	// RunGitStepChecks mutates polling schedule and last-error asynchronously.
	rows.gitSource.NextCheckAt = 0
	rows.gitSource.CheckedAt = 0
	rows.gitSource.LastError = ""
	password, err := repo.ArgoSourcePassword(rows.source)
	if err != nil {
		t.Fatal(err)
	}
	return rows, password
}

func (a *argoRestoreFixture) assertRestored(
	t *testing.T,
	f *restoreFixture,
) {
	t.Helper()
	rows, password := a.read(t, f)
	if !reflect.DeepEqual(a.rows, rows) || password != a.password {
		t.Fatal("restore changed retained ArgoCD rows or source credentials")
	}
	api := *f.api
	api.project.ID = a.projectID
	path := "/charts/" + rows.bundle.ChartName + "/" +
		rows.bundle.ChartVersion + ".tgz"
	argoSourceRequest(t, &api, rows.source, path, "", 401)
	chart := argoSourceRequest(t, &api, rows.source, path, password, 200)
	if !bytes.Equal(chart, a.chart) {
		t.Fatal("restore changed immutable chart bytes")
	}
	var dashboard repository.ArgoDashboard
	decodeStepLogTest(t, api.api(t, "GET", api.base()+"/argocd", nil, 200),
		&dashboard)
	if !dashboard.Connected || len(dashboard.History) != 1 ||
		dashboard.History[0].ID != a.deploymentID ||
		dashboard.History[0].Status != "succeeded" {
		t.Fatal("restore lost ArgoCD credentials, identity, or history")
	}
	var gitStatus struct {
		HasCredential bool `json:"has_credential"`
	}
	decodeStepLogTest(
		t,
		api.api(t, "GET", api.base()+"/steps/git-source", nil, 200),
		&gitStatus,
	)
	if !gitStatus.HasCredential {
		t.Fatal("restore lost encrypted Git ArgoCD credentials")
	}
	plan := prepareArgoPackage(t, &api, rows.bundle.ReleaseID)
	if plan.ChartSHA256 != rows.bundle.ChartSha256 {
		t.Fatal("restored package source changed the frozen workload")
	}
	if repositoryWrites, applicationWrites := a.upstream.ManagedWrites(); repositoryWrites != 1 ||
		applicationWrites != 1 ||
		a.upstream.Posts() != 1 {
		t.Fatal("restore replayed an ArgoCD write")
	}
	t.Log(
		"restored ArgoCD credentials, encrypted rows, immutable chart, history, and package preparation passed without replay",
	)
}
