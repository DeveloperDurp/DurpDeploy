//go:build e2e

package handler_test

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"durpdeploy/internal/argocd"
	"durpdeploy/internal/argocd/argocdtest"
	"durpdeploy/internal/auth"
	"durpdeploy/internal/db"
	"durpdeploy/internal/handler"
	"durpdeploy/internal/handler/api"
	"durpdeploy/internal/migrate"
	"durpdeploy/internal/repository"
	"durpdeploy/internal/runner"
	"durpdeploy/internal/secret"
	"durpdeploy/internal/server"
	"durpdeploy/internal/testutil"
	"durpdeploy/internal/testutil/gitfixture"

	"github.com/robfig/cron/v3"
)

func TestReleaseAtomicGitImportBackendParityE2E(t *testing.T) {
	t.Setenv("DURPDEPLOY_URL", "https://durpdeploy.example")
	remote := gitfixture.Start(t)
	folder := strings.Repeat("deployment/", 95) + "config"
	sha := remote.Commit(t, map[string]string{
		folder + "/steps.yaml": "version: 1\nsteps: [{name: ParityStep, " +
			"script: steps/run.sh, container_image: bash:5.2}]\n",
		folder + "/steps/run.sh": "echo parity\n",
		folder + "/argocd.yaml": "version: 1\nworkload_path: workloads\n" +
			"targets:\n  dev:\n    manifest_path: overlays/dev\n",
		"workloads/overlays/dev/cm.yaml": "apiVersion: v1\nkind: ConfigMap\n" +
			"metadata:\n  name: parity-v1\n",
	})
	upstream := argocdtest.NewManaged(t)

	for _, backend := range []string{"SQLite", "PostgreSQL", "SQLServer"} {
		t.Run(backend, func(t *testing.T) {
			conn, err := migrate.Run(projectUpdateDSN(t, backend))
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { testutil.Close(t, conn) })
			repo := repository.New(conn)
			box, err := secret.NewBox(
				[]byte("01234567890123456789012345678901"),
			)
			if err != nil {
				t.Fatal(err)
			}
			repo.SetSecretBox(box)
			repo.ArtifactClient.HTTP.Transport = remote.Transport
			rnr := runner.NewWithPodmanBinaryForTest(
				repo,
				runner.NewLogBroker(),
				setupTestPodman(t),
			)
			t.Cleanup(rnr.KillAll)
			router := server.NewRouter(
				repo,
				rnr,
				cron.NewParser(
					cron.Minute|cron.Hour|cron.Dom|cron.Month|cron.Dow,
				),
				handler.NewAuthHandler(repo),
			)
			pollCtx, cancel := context.WithCancel(t.Context())
			pollDone := make(chan struct{})
			go func() {
				defer close(pollDone)
				api.NewStepHandler(repo).RunGitStepChecks(pollCtx)
			}()
			t.Cleanup(func() { cancel(); <-pollDone })

			user, err := repo.Queries.CreateUser(
				t.Context(),
				db.CreateUserParams{
					Email: "parity-git-" + strings.ToLower(
						backend,
					) + "@example.test",
					Name:         "Admin",
					Role:         "admin",
					PasswordHash: "unused fixture hash",
				},
			)
			if err != nil {
				t.Fatal(err)
			}
			token, prefix, hash, err := auth.MintApiToken()
			if err != nil {
				t.Fatal(err)
			}
			if _, err := repo.Queries.CreateApiToken(
				t.Context(),
				db.CreateApiTokenParams{
					ID:          rand.Text(),
					UserID:      user.ID,
					Name:        "parity-token",
					TokenPrefix: prefix,
					TokenHash:   hash,
					Scope:       "global",
				},
			); err != nil {
				t.Fatal(err)
			}
			proj, err := repo.Queries.CreateProject(
				t.Context(),
				db.CreateProjectParams{Name: "parity-git-" + backend},
			)
			if err != nil {
				t.Fatal(err)
			}
			env, err := repo.Queries.CreateEnvironment(
				t.Context(),
				db.CreateEnvironmentParams{Name: "dev"},
			)
			if err != nil {
				t.Fatal(err)
			}

			doAPI := func(
				method, suffix string,
				body any,
				idemKey string,
			) *httptest.ResponseRecorder {
				var reader *bytes.Reader
				if body != nil {
					raw, err := json.Marshal(body)
					if err != nil {
						t.Fatal(err)
					}
					reader = bytes.NewReader(raw)
				} else {
					reader = bytes.NewReader(nil)
				}
				req := httptest.NewRequestWithContext(
					t.Context(),
					method,
					fmt.Sprintf("/api/v1/projects/%d%s", proj.ID, suffix),
					reader,
				)
				req.Header.Set("Authorization", "Bearer "+token)
				if body != nil {
					req.Header.Set("Content-Type", "application/json")
				}
				if idemKey != "" {
					req.Header.Set("Idempotency-Key", idemKey)
				}
				rec := httptest.NewRecorder()
				router.ServeHTTP(rec, req)
				return rec
			}

			recTarget := doAPI("PUT", "/argocd/application",
				repository.ArgoPackageInput{
					Config:        upstream.Config,
					EnvironmentID: env.ID,
					ManifestPath:  ".",
					Destination: argocd.Destination{
						Server:    "https://kubernetes.default.svc",
						Namespace: "application-dev",
					},
				}, "")
			if recTarget.Code != http.StatusOK {
				t.Fatalf(
					"PUT /argocd/application = %d %s",
					recTarget.Code,
					recTarget.Body.String(),
				)
			}
			recSrc := doAPI("PUT", "/steps/git-source", map[string]any{
				"repository_url": remote.URL,
				"branch":         "main",
				"folder":         folder,
			}, "")
			if recSrc.Code != http.StatusNoContent {
				t.Fatalf(
					"PUT /steps/git-source = %d %s",
					recSrc.Code,
					recSrc.Body.String(),
				)
			}

			var preview struct {
				CommitSHA            string `json:"commit_sha"`
				PreviewToken         string `json:"preview_token"`
				RequiresConfirmation bool   `json:"requires_confirmation"`
			}
			deadline := time.Now().Add(20 * time.Second)
			for time.Now().Before(deadline) {
				rec := doAPI("GET", "/steps/git-preview", nil, "")
				if rec.Code == http.StatusOK {
					if err := json.Unmarshal(
						rec.Body.Bytes(),
						&preview,
					); err != nil {
						t.Fatal(err)
					}
					if preview.CommitSHA == sha {
						break
					}
				}
				time.Sleep(50 * time.Millisecond)
			}
			if preview.CommitSHA != sha {
				t.Fatalf("did not stage %s on %s", sha, backend)
			}

			// Duplicate release collides (409) and rolls back Git import.
			if rec := doAPI("POST", "/releases", map[string]any{
				"version": "1.0.0",
			}, ""); rec.Code != http.StatusCreated {
				t.Fatalf("seed release = %d %s", rec.Code, rec.Body.String())
			}
			if rec := doAPI("POST", "/releases", map[string]any{
				"version":                 "1.0.0",
				"git_preview_token":       preview.PreviewToken,
				"confirm_git_replacement": true,
			}, ""); rec.Code != http.StatusConflict {
				t.Fatalf(
					"duplicate atomic release = %d %s",
					rec.Code,
					rec.Body.String(),
				)
			}
			rowAfterDup, err := repo.Queries.GetProjectGitSteps(
				t.Context(),
				proj.ID,
			)
			if err != nil || rowAfterDup.AppliedSha != "" ||
				rowAfterDup.PendingSha != sha {
				t.Fatalf(
					"%s rollback failed: %+v err=%v",
					backend,
					rowAfterDup,
					err,
				)
			}

			// Atomic import + release creation + idempotent replay.
			payload := map[string]any{
				"version":                 "1.1.0",
				"git_preview_token":       preview.PreviewToken,
				"confirm_git_replacement": true,
			}
			recRel := doAPI(
				"POST",
				"/releases",
				payload,
				"parity-atomic-"+backend,
			)
			if recRel.Code != http.StatusCreated {
				t.Fatalf(
					"%s atomic release = %d %s",
					backend,
					recRel.Code,
					recRel.Body.String(),
				)
			}
			var rel db.Release
			if err := json.Unmarshal(recRel.Body.Bytes(), &rel); err != nil {
				t.Fatal(err)
			}
			if rel.CommitSha != sha ||
				!strings.Contains(rel.StepsJson, "ParityStep") {
				t.Fatalf("%s unexpected release: %+v", backend, rel)
			}
			snap, err := repo.Queries.GetReleaseArgoGitSnapshot(
				t.Context(),
				rel.ID,
			)
			if err != nil || snap.CommitSha != sha || snap.Folder != folder {
				t.Fatalf(
					"%s missing ArgoCD snapshot: %+v err=%v",
					backend,
					snap,
					err,
				)
			}
			recReplay := doAPI(
				"POST",
				"/releases",
				payload,
				"parity-atomic-"+backend,
			)
			if recReplay.Code != http.StatusCreated ||
				recReplay.Header().Get("Idempotency-Replayed") != "true" {
				t.Fatalf(
					"%s replay = %d hdr=%q",
					backend,
					recReplay.Code,
					recReplay.Header().Get("Idempotency-Replayed"),
				)
			}
			logs, err := repo.Queries.ListAuditLogs(t.Context(), 100)
			if err != nil {
				t.Fatal(err)
			}
			importedCount := 0
			for _, entry := range logs {
				if entry.Action == "create_release" && entry.Details.Valid &&
					strings.Contains(
						entry.Details.String,
						`"git_imported":true`,
					) &&
					strings.Contains(
						entry.Details.String,
						fmt.Sprintf(`"git_imported_sha":%q`, sha),
					) {
					importedCount++
				}
			}
			if importedCount != 1 {
				t.Fatalf(
					"%s git_imported audit count = %d, want 1",
					backend,
					importedCount,
				)
			}
		})
	}
}
