package api

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"

	"durpdeploy/internal/auth"
	"durpdeploy/internal/db"
	"durpdeploy/internal/repository"
	"durpdeploy/internal/stepdefinition"
	"durpdeploy/internal/testutil/sqlitefixture"
)

func TestGitStepPlanRequiresPreviousStagingCanonicalDiff(t *testing.T) {
	trueVal := true
	falseVal := false
	base := stepdefinition.Definition{
		Kind:            stepdefinition.Script,
		Name:            "Deploy",
		ScriptBody:      "echo ok",
		Interpreter:     "bash",
		ExecutionTarget: "local",
		ContainerImage:  "harbor.durp.info/dockerhub/library/bash:5.2",
		SortOrder:       1,
		VariableNames:   []string{},
	}

	// Explicit true matches omitted default with no update.
	planSame := gitStepPlan{}
	nextTrue := base
	nextTrue.RequiresPreviousStaging = &trueVal
	if err := planSame.matchStep(
		gitStepRow{ID: 1, Definition: base}, nextTrue, 0, 0,
	); err != nil {
		t.Fatal(err)
	}
	if len(planSame.result.Changes) != 0 {
		t.Fatalf(
			"expected explicit true to match default without changes, got %+v",
			planSame.result.Changes,
		)
	}

	// Changing from default (omitted/true) to false emits an update with diff.
	planFalse := gitStepPlan{includeDiff: true, diffBudget: 65536}
	nextFalse := base
	nextFalse.RequiresPreviousStaging = &falseVal
	if err := planFalse.matchStep(
		gitStepRow{ID: 1, Definition: base}, nextFalse, 0, 0,
	); err != nil {
		t.Fatal(err)
	}
	if len(planFalse.result.Changes) != 1 ||
		planFalse.result.Changes[0].Action != "update" ||
		!strings.Contains(
			planFalse.result.Changes[0].Diff,
			"requires_previous_staging: false",
		) {
		t.Fatalf(
			"expected diff showing requires_previous_staging: false, got %+v",
			planFalse.result.Changes,
		)
	}
}

func TestValidateGitStepPayloadCombinedAnsibleBundleLimits(t *testing.T) {
	const size = stepdefinition.MaxAnsibleBundleFileBytes
	content := strings.Repeat("a", size)
	steps := make([]stepdefinition.Definition, 16)
	for i := range steps {
		steps[i] = stepdefinition.Definition{
			Kind: stepdefinition.AnsibleKind,
			Ansible: &stepdefinition.Ansible{
				Playbook: content, PlaybookPath: "site.yml",
				Files: stepdefinition.BundleFiles{
					"a": content, "b": content, "c": content,
				},
			},
		}
	}
	if err := validateGitStepPayload(steps); err != nil {
		t.Fatalf("exact 16 MiB rejected: %v", err)
	}
	steps[0].Ansible.Files["extra"] = "x"
	err := validateGitStepPayload(steps)
	if err == nil ||
		err.Error() != "combined Ansible bundle content exceeds 16777216 bytes" {
		t.Fatalf("expected combined limit error at 16 MiB + 1, got %v", err)
	}
}

func TestValidateGitApprovalDeepClonesAnsible(t *testing.T) {
	repo := repository.New(sqlitefixture.Memory(t))
	project, err := repo.Queries.CreateProject(
		t.Context(), db.CreateProjectParams{Name: "ansible-approval"},
	)
	if err != nil {
		t.Fatal(err)
	}
	makeStep := func(path string, files stepdefinition.BundleFiles) []stepdefinition.Definition {
		return []stepdefinition.Definition{{
			Kind: stepdefinition.AnsibleKind, Name: "Deploy", SortOrder: 1,
			ExecutionTarget: "local", AgentExecutionMode: "host",
			ContainerImage: "example/ansible:1", NetworkMode: "none",
			VariableNames: []string{},
			Ansible: &stepdefinition.Ansible{
				Connection:   "local",
				Playbook:     "- hosts: localhost\n  tasks: []\n",
				PlaybookPath: path,
				Inventory:    "all: {hosts: {localhost: {}}}\n",
				Files:        files,
			},
		}}
	}

	// Missing PlaybookPath with Files must fail drift check without mutating desired.
	unnormPath := makeStep("", stepdefinition.BundleFiles{
		"tasks/a.yml": "- debug: {msg: hi}\n",
	})
	if err := validateGitApproval(
		t.Context(), repo, project.ID, unnormPath,
	); !errors.Is(err, errGitCandidateInvalid) {
		t.Fatalf("empty PlaybookPath: got %v, want errGitCandidateInvalid", err)
	}
	if unnormPath[0].Ansible.PlaybookPath != "" {
		t.Fatalf("mutated PlaybookPath: %q", unnormPath[0].Ansible.PlaybookPath)
	}

	// Non-nil empty Files map must fail drift check without mutating desired.
	emptyFiles := makeStep("", stepdefinition.BundleFiles{})
	if err := validateGitApproval(
		t.Context(), repo, project.ID, emptyFiles,
	); !errors.Is(err, errGitCandidateInvalid) {
		t.Fatalf("empty Files map: got %v, want errGitCandidateInvalid", err)
	}
	if emptyFiles[0].Ansible.Files == nil {
		t.Fatal("mutated Files map to nil")
	}

	// Normalized bundle passes.
	normalized := makeStep("playbook.yml", stepdefinition.BundleFiles{
		"tasks/a.yml": "- debug: {msg: hi}\n",
	})
	if err := validateGitApproval(
		t.Context(), repo, project.ID, normalized,
	); err != nil {
		t.Fatalf("normalized Ansible step rejected: %v", err)
	}
}

func TestGitStepImportAPIRejectsUnnormalizedAnsibleCandidate(t *testing.T) {
	repo := repository.New(sqlitefixture.Memory(t))
	ctx := t.Context()
	project, err := repo.Queries.CreateProject(
		ctx, db.CreateProjectParams{Name: "ansible-import-api"},
	)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := repo.Queries.CreateStep(ctx, db.CreateStepParams{
		ProjectID: project.ID, Name: "Existing Step", ScriptBody: "echo keep",
		SortOrder: 1, TimeoutSeconds: 60, Interpreter: "bash",
		ContainerImage: "example/bash:5", AgentExecutionMode: "host",
		VariableNames: "[]",
	}); err != nil {
		t.Fatal(err)
	}
	user, err := repo.Queries.CreateUser(ctx, db.CreateUserParams{
		Email: "git-import@example.test", Name: "Admin", Role: "admin",
		PasswordHash: "test-hash",
	})
	if err != nil {
		t.Fatal(err)
	}
	rawToken, prefix, hash, err := auth.MintApiToken()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := repo.Queries.CreateApiToken(ctx, db.CreateApiTokenParams{
		ID: "tok-git-unnorm", UserID: user.ID, Name: "test",
		TokenPrefix: prefix, TokenHash: hash, Scope: "global",
	}); err != nil {
		t.Fatal(err)
	}
	pending, err := json.Marshal([]stepdefinition.Definition{{
		Kind: stepdefinition.AnsibleKind, Name: "Deploy", SortOrder: 1,
		ExecutionTarget: "local", AgentExecutionMode: "host",
		ContainerImage: "example/ansible:1", NetworkMode: "none",
		VariableNames: []string{},
		Ansible: &stepdefinition.Ansible{
			Connection: "local",
			Playbook:   "- hosts: localhost\n  tasks: []\n",
			Inventory:  "all: {hosts: {localhost: {}}}\n",
			Files: stepdefinition.BundleFiles{
				"tasks/a.yml": "- debug: {msg: hi}\n",
			},
		},
	}})
	if err != nil {
		t.Fatal(err)
	}
	if err := repo.Queries.CreateProjectGitSteps(
		ctx, db.CreateProjectGitStepsParams{
			ProjectID: project.ID, Generation: "gen1",
			SourceJson: `{"repository_url":"https://example.invalid/repo.git",` +
				`"branch":"main","folder":"."}`,
			NextCheckAt: 100,
		},
	); err != nil {
		t.Fatal(err)
	}
	if err := repo.Queries.SaveProjectGitCheck(
		ctx, db.SaveProjectGitCheckParams{
			CheckedAt: 100, PendingSha: "deadbeef",
			PendingSteps: string(pending), ProjectID: project.ID,
			Generation: "gen1", NextCheckAt: 100,
		},
	); err != nil {
		t.Fatal(err)
	}

	router := chi.NewRouter()
	stepH := NewStepHandler(repo)
	router.Group(func(r chi.Router) {
		r.Use(auth.ApiTokenMiddleware(repo))
		r.Use(auth.RequireProjectAccess(repo))
		r.Get("/api/v1/projects/{id}/steps/git-preview", stepH.PreviewGitSteps)
		r.Post("/api/v1/projects/{id}/steps/git-import", stepH.ImportGitSteps)
	})

	req := httptest.NewRequest(
		http.MethodGet,
		fmt.Sprintf("/api/v1/projects/%d/steps/git-preview", project.ID),
		nil,
	)
	req.Header.Set("Authorization", "Bearer "+rawToken)
	previewRec := httptest.NewRecorder()
	router.ServeHTTP(previewRec, req)
	if previewRec.Code != http.StatusOK {
		t.Fatalf("preview status=%d body=%s", previewRec.Code, previewRec.Body)
	}
	var preview gitStepsResult
	if err := json.Unmarshal(previewRec.Body.Bytes(), &preview); err != nil {
		t.Fatalf("decode preview: %v", err)
	}
	if preview.PreviewToken == "" {
		t.Fatal("expected non-empty preview_token")
	}

	body, err := json.Marshal(gitStepsRequest{
		PreviewToken: preview.PreviewToken, ConfirmReplacement: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	importReq := httptest.NewRequest(
		http.MethodPost,
		fmt.Sprintf("/api/v1/projects/%d/steps/git-import", project.ID),
		bytes.NewReader(body),
	)
	importReq.Header.Set("Authorization", "Bearer "+rawToken)
	importReq.Header.Set("Content-Type", "application/json")
	importRec := httptest.NewRecorder()
	router.ServeHTTP(importRec, importReq)

	if importRec.Code != http.StatusConflict {
		t.Fatalf(
			"import status=%d want 409 body=%s",
			importRec.Code,
			importRec.Body,
		)
	}
	var errResp struct {
		Error string `json:"error"`
	}
	if err := json.Unmarshal(importRec.Body.Bytes(), &errResp); err != nil {
		t.Fatalf("decode import error: %v", err)
	}
	if errResp.Error != errGitCandidateInvalid.Error() {
		t.Fatalf("error=%q want %q", errResp.Error, errGitCandidateInvalid)
	}
	steps, err := repo.Queries.ListStepsByProject(ctx, project.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(steps) != 1 || steps[0].Name != "Existing Step" ||
		steps[0].ScriptBody != "echo keep" {
		t.Fatalf("project steps changed after rejected import: %+v", steps)
	}
	row, err := repo.Queries.GetProjectGitSteps(ctx, project.ID)
	if err != nil {
		t.Fatal(err)
	}
	if row.AppliedSha != "" {
		t.Fatalf("expected AppliedSha empty, got %q", row.AppliedSha)
	}
}
