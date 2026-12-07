package agentserver_test

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"durpdeploy/internal/staging"
	agentartifact "github.com/DeveloperDurp/durpdeploy-agent/artifact"

	agentproto "github.com/DeveloperDurp/durpdeploy-agent/protocol"
	"github.com/DeveloperDurp/durpdeploy-agent/resourcepolicy"
)

func TestWaitingLegacyPollCannotClaimNewV3Capabilities(t *testing.T) {
	for _, protocol := range []string{"agent/1", "agent/2", "agent/3"} {
		t.Run(protocol, func(t *testing.T) {
			// Given an authenticated legacy poll waiting for work.
			f := newAgentFixture(t)
			capabilities := ""
			if protocol != "agent/1" {
				capabilities = `,"supported_interpreters":["bash"]`
			}
			if protocol == "agent/3" {
				capabilities += `,"execution_modes":["host"],"container_runtimes":[],"container_interpreters":[]`
			}
			legacy := fmt.Sprintf(
				`{"protocol":%q,"agent_version":"waiting-legacy"%s}`,
				protocol,
				capabilities,
			)
			old := startConcurrentPoll(
				t,
				f,
				concurrentPollCall{ctx: t.Context(), body: legacy},
			)
			waitPollVersion(t, f, "waiting-legacy")

			// When a concurrent HTTP poll replaces that identity's capabilities.
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			newPoll := startConcurrentPoll(
				t,
				f,
				concurrentPollCall{ctx: ctx, body: containerPollBody},
			)
			waitPollVersion(t, f, "test-v3")
			cancel()
			<-newPoll
			id := seedPollPayload(t, f, "pending", "test-agent")
			if _, err := f.repo.DB.ExecContext(
				t.Context(),
				`UPDATE deployment_steps
				SET agent_execution_mode='container', container_image='harbor.durp.info/dockerhub/library/alpine:3.20',
				variable_names='[]' WHERE deployment_id=?`,
				id,
			); err != nil {
				t.Fatal(err)
			}

			// Then the stale request gets no work and does not issue a claim.
			select {
			case result := <-old:
				if result.err != nil || result.status != http.StatusNoContent {
					t.Fatalf(
						"legacy poll status=%d error=%v",
						result.status,
						result.err,
					)
				}
			case <-time.After(3 * time.Second):
				t.Fatal("stale legacy poll did not return")
			}
			claim, err := f.repo.Queries.GetRemoteDeploymentClaim(
				t.Context(),
				id,
			)
			if err != nil || claim.State != "waiting" ||
				claim.ClaimTokenHash != nil {
				t.Fatalf("stale poll issued claim=%+v error=%v", claim, err)
			}
			assertAgentStatus(
				t,
				postAgent(t, f, agentproto.PollPath, containerPollBody),
				200,
			)
		})
	}
}

type concurrentPollResult struct {
	status int
	err    error
}

const concurrentPollGrace = 5 * time.Second

type concurrentPollCall struct {
	ctx            context.Context
	body           string
	staging        bool
	artifact       bool
	resourcePolicy string
}

func startConcurrentPoll(
	t *testing.T,
	f agentFixture,
	call concurrentPollCall,
) <-chan concurrentPollResult {
	t.Helper()
	request, err := http.NewRequestWithContext(call.ctx, http.MethodPost,
		f.server.URL+agentproto.PollPath, strings.NewReader(call.body))
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Content-Type", "application/json")
	if call.resourcePolicy != "" {
		request.Header.Set(resourcepolicy.CapabilityHeader, call.resourcePolicy)
	}
	if call.staging {
		request.Header.Set(staging.CapabilityHeader, staging.Capability)
	}
	if call.artifact {
		request.Header.Set(
			agentartifact.CapabilityHeader,
			agentartifact.Capability,
		)
	}
	done := make(chan concurrentPollResult, 1)
	client := *f.client
	client.Timeout = agentproto.PollInterval + concurrentPollGrace
	go func() {
		response, err := client.Do(request)
		result := concurrentPollResult{err: err}
		if response != nil {
			result.status = response.StatusCode
			response.Body.Close()
		}
		done <- result
	}()
	return done
}

func waitPollVersion(t *testing.T, f agentFixture, version string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), concurrentPollGrace)
	defer cancel()
	tick := time.NewTicker(10 * time.Millisecond)
	defer tick.Stop()
	for {
		agent, err := f.repo.Queries.GetAgent(ctx, "test-agent")
		if err != nil {
			t.Fatal(err)
		}
		if agent.AgentVersion.String == version {
			return
		}
		select {
		case <-tick.C:
		case <-ctx.Done():
			t.Fatalf("poll version %q was not recorded (last version %q)",
				version, agent.AgentVersion.String)
		}
	}
}
