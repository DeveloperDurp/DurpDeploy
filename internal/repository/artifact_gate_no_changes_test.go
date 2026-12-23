package repository

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"sync"
	"testing"

	"durpdeploy/internal/artifact"
	"durpdeploy/internal/db"
	"durpdeploy/internal/secret"
)

func seedAutoApproveDeployment(
	t *testing.T,
	repo *Repository,
	skipEnabled bool,
	classification, reason string,
) (int64, string) {
	t.Helper()
	stepsJSON := `[{"name":"generate","container_image":"harbor.durp.info/dockerhub/library/bash:5.2","approval_artifact_path":"tfplan","approval_review_path":"review.json","approval_review_format":"terraform","skip_approval_when_no_changes":false},{"name":"apply","container_image":"harbor.durp.info/dockerhub/library/bash:5.2"}]`
	if skipEnabled {
		stepsJSON = `[{"name":"generate","container_image":"harbor.durp.info/dockerhub/library/bash:5.2","approval_artifact_path":"tfplan","approval_review_path":"review.json","approval_review_format":"terraform","skip_approval_when_no_changes":true},{"name":"apply","container_image":"harbor.durp.info/dockerhub/library/bash:5.2"}]`
	}
	if _, err := repo.Queries.UpdateRelease(
		t.Context(),
		db.UpdateReleaseParams{
			ID:        1,
			ProjectID: 1,
			Version:   "auto-skip-test",
			StepsJson: stepsJSON,
		},
	); err != nil {
		t.Fatal(err)
	}
	created, err := repo.CreateDeployment(
		t.Context(),
		db.CreateDeploymentParams{
			ReleaseID:     1,
			EnvironmentID: 1,
			Status:        "pending",
		},
	)
	if err != nil {
		t.Fatal(err)
	}
	id := created.Deployment.ID
	if _, _, err := repo.BeginArtifactGateRun(t.Context(), id); err != nil {
		t.Fatal(err)
	}
	data := []byte("immutable-no-change-plan-bundle")
	hash := sha256.Sum256(data)
	checksum := hex.EncodeToString(hash[:])
	now, err := repo.Queries.CurrentUnixTime(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if err := repo.SaveArtifactGate(
		t.Context(),
		db.CreateArtifactGateParams{
			DeploymentID:           id,
			StepIndex:              0,
			ArtifactPath:           "tfplan",
			ArtifactSha256:         checksum,
			BundleSha256:           checksum,
			BundleSize:             int64(len(data)),
			Review:                 `{"create":0,"update":0,"delete":0,"read":0}`,
			NoChangeClassification: classification,
			ClassificationReason:   reason,
			CreatedAt:              now,
			ExpiresAt:              now + 86400,
		},
		bytes.NewReader(data),
	); err != nil {
		t.Fatal(err)
	}
	if err := repo.PauseArtifactGate(t.Context(), id, 1); err != nil {
		t.Fatal(err)
	}
	return id, checksum
}

func TestArtifactGateAutoApproveNoChangesAcrossDatabases(t *testing.T) {
	forEachDeploymentCreationEngine(t, func(t *testing.T, name string) {
		first, second := openDeploymentCreationEngine(
			t,
			newDeploymentCreationEngine(t, name),
		)
		box, err := secret.NewBox(make([]byte, 32))
		if err != nil {
			t.Fatal(err)
		}
		first.SetSecretBox(box)
		second.SetSecretBox(box)

		// 1. Disabled toggle must refuse automatic approval.
		disabledID, disabledChecksum := seedAutoApproveDeployment(
			t,
			first,
			false,
			artifact.ClassificationNoChanges,
			artifact.ReasonTerraformPlanNoChanges,
		)
		if err := first.AutoApproveNoChangeArtifact(
			t.Context(), disabledID, 0, 1, disabledChecksum,
		); !errors.Is(err, ErrArtifactGate) {
			t.Fatalf("disabled toggle accepted: %v", err)
		}
		if err := first.RejectArtifact(
			t.Context(), disabledID, "cancelled",
		); err != nil {
			t.Fatal(err)
		}

		// 2. Changed classification must refuse automatic approval.
		changedID, changedChecksum := seedAutoApproveDeployment(
			t,
			first,
			true,
			artifact.ClassificationChanges,
			artifact.ReasonOutputChangesPresent,
		)
		if err := first.AutoApproveNoChangeArtifact(
			t.Context(), changedID, 0, 1, changedChecksum,
		); !errors.Is(err, ErrArtifactGate) {
			t.Fatalf("changed classification accepted: %v", err)
		}
		if err := first.RejectArtifact(
			t.Context(), changedID, "cancelled",
		); err != nil {
			t.Fatal(err)
		}

		// 3. Concurrent automatic approval must produce exactly one winner.
		eligibleID, eligibleChecksum := seedAutoApproveDeployment(
			t,
			first,
			true,
			artifact.ClassificationNoChanges,
			artifact.ReasonTerraformPlanNoChanges,
		)
		results := make(chan error, 2)
		var wg sync.WaitGroup
		for _, conn := range []*Repository{first, second} {
			wg.Add(1)
			go func(r *Repository) {
				defer wg.Done()
				results <- r.AutoApproveNoChangeArtifact(
					t.Context(), eligibleID, 0, 1, eligibleChecksum,
				)
			}(conn)
		}
		wg.Wait()
		close(results)
		winners := 0
		for err := range results {
			if err == nil {
				winners++
			} else if !errors.Is(err, ErrArtifactGate) {
				t.Fatalf("unexpected concurrent error: %v", err)
			}
		}
		if winners != 1 {
			t.Fatalf("winners=%d, want 1", winners)
		}
		gate, err := first.Queries.GetArtifactGate(
			t.Context(),
			db.GetArtifactGateParams{DeploymentID: eligibleID, StepIndex: 0},
		)
		if err != nil {
			t.Fatal(err)
		}
		if gate.Status != "approved" ||
			gate.DecisionKind != ArtifactDecisionAutomaticNoChanges ||
			gate.DecisionReason != artifact.ReasonTerraformPlanNoChanges ||
			gate.ApprovedBy.Valid || !gate.ApprovedAt.Valid {
			t.Fatalf("unexpected gate row: %+v", gate)
		}
		deployment, err := first.Queries.GetDeployment(t.Context(), eligibleID)
		if err != nil {
			t.Fatal(err)
		}
		if deployment.Status != "pending" {
			t.Fatalf("deployment status=%q, want pending", deployment.Status)
		}
		// Audit event must exist with NULL user_id and non-secret details.
		logs, err := first.Queries.ListAuditLogs(t.Context(), 20)
		if err != nil {
			t.Fatal(err)
		}
		foundAudit := false
		for _, entry := range logs {
			if entry.Action == AuditActionArtifactApprovalSkipped &&
				entry.EntityType == "deployment" &&
				entry.EntityID.Valid && entry.EntityID.Int64 == eligibleID {
				foundAudit = true
				if entry.UserID.Valid {
					t.Fatalf("fabricated human approver in audit: %+v", entry)
				}
				var details map[string]any
				if err := json.Unmarshal([]byte(entry.Details.String), &details); err != nil {
					t.Fatalf("invalid audit details JSON: %v", err)
				}
				if details["decision_kind"] != ArtifactDecisionAutomaticNoChanges ||
					details["artifact_sha256"] != eligibleChecksum {
					t.Fatalf("unexpected audit details: %+v", details)
				}
			}
		}
		if !foundAudit {
			t.Fatal("missing artifact_approval_skipped audit entry")
		}
		// Clean up the active deployment slot before testing recovery.
		if err := first.Queries.UpdateDeploymentStatus(
			t.Context(),
			db.UpdateDeploymentStatusParams{
				ID:     eligibleID,
				Status: "succeeded",
			},
		); err != nil {
			t.Fatal(err)
		}

		// 4. Recovery finds stranded eligible gate exactly once.
		recoverID, _ := seedAutoApproveDeployment(
			t,
			first,
			true,
			artifact.ClassificationNoChanges,
			artifact.ReasonTerraformPlanNoChanges,
		)
		recovered, err := first.RecoverAutoApproveArtifactGates(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		if len(recovered) != 1 || recovered[0].DeploymentID != recoverID {
			t.Fatalf("recovered=%+v, want deployment %d", recovered, recoverID)
		}
		recoveredAgain, err := first.RecoverAutoApproveArtifactGates(
			t.Context(),
		)
		if err != nil {
			t.Fatal(err)
		}
		if len(recoveredAgain) != 0 {
			t.Fatalf("duplicate recovery returned %+v", recoveredAgain)
		}
	})
}

func TestArtifactGateAutoApproveRollsBackWhenAuditInsertFails(t *testing.T) {
	repo, _ := openDeploymentCreationEngine(
		t,
		newDeploymentCreationEngine(t, "SQLite"),
	)
	box, err := secret.NewBox(make([]byte, 32))
	if err != nil {
		t.Fatal(err)
	}
	repo.SetSecretBox(box)

	deploymentID, checksum := seedAutoApproveDeployment(
		t,
		repo,
		true,
		artifact.ClassificationNoChanges,
		artifact.ReasonTerraformPlanNoChanges,
	)

	if _, err := repo.DB.ExecContext(
		t.Context(),
		`CREATE TRIGGER fail_audit_insert
		 BEFORE INSERT ON audit_log
		 BEGIN
		   SELECT RAISE(ABORT, 'audit_log unavailable');
		 END;`,
	); err != nil {
		t.Fatal(err)
	}

	if err := repo.AutoApproveNoChangeArtifact(
		t.Context(),
		deploymentID,
		0,
		1,
		checksum,
	); err == nil {
		t.Fatal(
			"expected AutoApproveNoChangeArtifact to fail when audit insert fails",
		)
	}

	gate, err := repo.Queries.GetArtifactGate(
		t.Context(),
		db.GetArtifactGateParams{DeploymentID: deploymentID, StepIndex: 0},
	)
	if err != nil {
		t.Fatal(err)
	}
	if gate.Status != "awaiting" || gate.DecisionKind != "" ||
		gate.ApprovedAt.Valid || gate.ApprovedBy.Valid {
		t.Fatalf("gate state committed despite audit failure: %+v", gate)
	}
	dep, err := repo.Queries.GetDeployment(t.Context(), deploymentID)
	if err != nil {
		t.Fatal(err)
	}
	if dep.Status != "awaiting_artifact_approval" {
		t.Fatalf(
			"deployment transitioned to %q despite audit failure",
			dep.Status,
		)
	}
	logs, err := repo.Queries.ListAuditLogs(t.Context(), 20)
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range logs {
		if entry.Action == AuditActionArtifactApprovalSkipped {
			t.Fatalf("unexpected audit entry after rollback: %+v", entry)
		}
	}

	// Once audit writes succeed again, automatic approval commits cleanly.
	if _, err := repo.DB.ExecContext(
		t.Context(),
		`DROP TRIGGER fail_audit_insert`,
	); err != nil {
		t.Fatal(err)
	}
	if err := repo.AutoApproveNoChangeArtifact(
		t.Context(),
		deploymentID,
		0,
		1,
		checksum,
	); err != nil {
		t.Fatalf("retry after trigger removal failed: %v", err)
	}
	gate, err = repo.Queries.GetArtifactGate(
		t.Context(),
		db.GetArtifactGateParams{DeploymentID: deploymentID, StepIndex: 0},
	)
	if err != nil {
		t.Fatal(err)
	}
	if gate.Status != "approved" ||
		gate.DecisionKind != ArtifactDecisionAutomaticNoChanges ||
		gate.ApprovedBy.Valid {
		t.Fatalf("unexpected gate after retry: %+v", gate)
	}
}
