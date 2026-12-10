package repository_test

import (
	"testing"

	"durpdeploy/internal/config"
	"durpdeploy/internal/db"
	"durpdeploy/internal/repository"
	agentproto "github.com/DeveloperDurp/durpdeploy-agent/protocol"
	"github.com/stretchr/testify/require"
)

func TestCustomResourcePolicyPermitsRemoteQueueAndClaims(t *testing.T) {
	for _, withPackage := range []bool{false, true} {
		t.Run(
			map[bool]string{false: "plain", true: "package"}[withPackage],
			func(t *testing.T) {
				settings := config.Defaults()
				settings.Limits.Container.PIDs = 160
				settings.Limits.Container.HelperPIDs = 8
				settings.Limits.Execution.MaxRetries++
				settings.Limits.Staging.PayloadBytes++
				if withPackage {
					settings.Limits.Artifact.DownloadBytes++
				}
				testLocalResourcePolicyClaims(t, settings, withPackage)
			},
		)
	}
}

func seedPolicyStep(t *testing.T, r *repository.Repository, withPackage bool) {
	t.Helper()
	_, err := r.DB.ExecContext(t.Context(), `
INSERT INTO agent_labels VALUES('a','other');
INSERT INTO agent_environment_labels(agent_id,environment_id) VALUES('a',2);
UPDATE deployments SET status='running' WHERE id=3;
UPDATE deployment_steps SET max_retries=0;`)
	require.NoError(t, err)
	if withPackage {
		_, err := r.DB.ExecContext(t.Context(), `
INSERT INTO agent_artifact_capabilities(agent_id) VALUES('a');
INSERT INTO package_repositories(id,project_id,name,url_template,auth_type) VALUES(1,1,'fixture','https://fixture.invalid/{version}.zip','noauth');
INSERT INTO deployment_artifacts(deployment_id,repository_id,url,version,sha256,size) SELECT id,1,'https://fixture.invalid/1.zip','1','aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa',100 FROM deployments;`)
		require.NoError(t, err)
	}
}

func testLocalResourcePolicyClaims(
	t *testing.T,
	settings config.Config,
	withPackage bool,
) {
	t.Helper()
	r := remoteFixture(t)
	configured := repository.NewConfigured(r.DB, settings)
	seedPolicyStep(t, r, withPackage)
	if withPackage &&
		settings.Limits.Artifact.DownloadBytes > config.Defaults().Limits.Artifact.DownloadBytes {
		_, err := r.DB.ExecContext(
			t.Context(),
			"UPDATE deployment_artifacts SET size=?",
			settings.Limits.Artifact.DownloadBytes,
		)
		require.NoError(t, err)
	}
	agent, err := r.Queries.GetAgent(t.Context(), "a")
	require.NoError(t, err)
	n, err := configured.RecordAgentPollCapabilities(
		t.Context(),
		db.HeartbeatAgentParams{
			ID: "a", CertificateFingerprint: agent.CertificateFingerprint,
			Now: ni(200),
		},
		repository.AgentPollCapabilities{
			PollRequest: agentproto.PollRequest{
				ProtocolEnvelope: agentproto.ProtocolEnvelope{
					Protocol: agentproto.AgentV1,
				},
			},
			Artifact: withPackage,
		},
	)
	require.NoError(t, err)
	require.EqualValues(t, 1, n)
	n, err = configured.QueueRemoteStepRuns(t.Context(), 3, 0)
	require.NoError(t, err)
	require.EqualValues(t, 1, n)
	_, claimed, err := configured.ClaimRemoteStepPayload(
		t.Context(),
		"a",
		func(snapshot repository.RemotePayloadSnapshot) (repository.RemotePreparedClaim, error) {
			require.NotEmpty(t, snapshot.Steps)
			return repository.RemotePreparedClaim{
				Token: "fixture", TokenHash: make([]byte, 32), Ciphertext: []byte("fixture"),
			}, nil
		},
	)
	require.NoError(t, err)
	require.True(t, claimed)
}
