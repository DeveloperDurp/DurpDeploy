//go:build e2e

package api_test

import (
	"database/sql"
	"fmt"
	"net/http"
	"testing"

	"github.com/stretchr/testify/require"

	"durpdeploy/internal/db"
)

func TestDeploymentCancellationResponsesE2E(t *testing.T) {
	f := newArtifactE2E(t, fakePodman(t))
	seedUnadvertisedAgent(t, f)
	release := seedRelease(t, f.h.repo, f.project.ID)
	q := f.h.repo.Queries
	const webIneligible = "Deployment cannot be cancelled in its current state"
	tests := []struct {
		name, status    string
		assigned, claim bool
		apiCode         int
		apiResponse     string
		webCode         int
		webResponse     string
	}{
		{
			name:   "assigned queue with missing step snapshot",
			status: "queued", assigned: true,
			apiCode: 409, apiResponse: `{"error":"Cannot cancel deployment in its current state"}`,
			webCode: 409, webResponse: webIneligible,
		},
		{
			name: "local approval", status: "pending_approval",
			apiCode: 200, apiResponse: `{"status":"cancelled"}`,
			webCode: 200, webResponse: `data-deployment-status="cancelled"`,
		},
		{
			name:        "assigned artifact gate",
			status:      "awaiting_artifact_approval",
			assigned:    true,
			apiCode:     200,
			apiResponse: `{"status":"cancelled"}`,
			webCode:     200,
			webResponse: `data-deployment-status="cancelled"`,
		},
		{
			name:        "remote pending",
			status:      "pending",
			assigned:    true,
			claim:       true,
			apiCode:     200,
			apiResponse: `{"status":"cancelled"}`,
			webCode:     200,
			webResponse: `data-deployment-status="cancelled"`,
		},
		{
			name:        "remote lifecycle conflict",
			status:      "succeeded",
			assigned:    true,
			apiCode:     422,
			apiResponse: `{"error":"Cannot cancel a deployment in its current state"}`,
			webCode:     400,
			webResponse: webIneligible,
		},
		{
			name:        "local terminal",
			status:      "succeeded",
			apiCode:     422,
			apiResponse: `{"error":"Cannot cancel a deployment that is not running"}`,
			webCode:     400,
			webResponse: webIneligible,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			cancelPath := func(t *testing.T) string {
				t.Helper()
				ctx := t.Context()
				d, err := q.CreateDeployment(ctx, db.CreateDeploymentParams{
					ReleaseID: release.ID, EnvironmentID: f.environment.ID,
					Status: tc.status,
					AssignedAgentID: sql.NullString{
						String: "policy-agent", Valid: tc.assigned,
					},
				})
				require.NoError(t, err)
				if tc.claim {
					n, err := q.CreateRemoteDeploymentClaim(ctx, d.ID)
					require.NoError(t, err)
					require.EqualValues(t, 1, n)
				}
				return fmt.Sprintf("/deployments/%d/cancel", d.ID)
			}
			t.Run("API", func(t *testing.T) {
				body := f.api(
					t,
					"POST",
					"/api/v1"+cancelPath(t),
					nil,
					tc.apiCode,
				)
				require.Equal(t, tc.apiResponse+"\n", string(body))
			})
			t.Run("web", func(t *testing.T) {
				body := f.web(
					t,
					"POST",
					cancelPath(t),
					nil,
					tc.webCode,
					cancellationHTMX,
				)
				if tc.webCode == http.StatusOK {
					require.Contains(t, body, tc.webResponse)
					return
				}
				require.Equal(t, tc.webResponse+"\n", body)
			})
		})
	}
}

func TestDeploymentCancellationWebReloadErrorE2E(t *testing.T) {
	f := newArtifactE2E(t, fakePodman(t))
	release := seedRelease(t, f.h.repo, f.project.ID)
	d := seedDeployment(t, f.h.repo, release.ID, f.environment.ID, "running")
	f.h.runner.RegisterCancel(d.ID, func() {
		if err := f.h.repo.Queries.DeleteDeployment(
			t.Context(),
			d.ID,
		); err != nil {
			t.Error(err)
		}
	})
	defer f.h.runner.UnregisterCancel(d.ID)
	path := fmt.Sprintf("/deployments/%d/cancel", d.ID)
	body := f.web(t, "POST", path, nil, 500, cancellationHTMX)
	if body != "Internal server error\n" {
		t.Fatalf("web reload error=%q", body)
	}
}

func cancellationHTMX(
	req *http.Request,
) {
	req.Header.Set("HX-Request", "true")
}
