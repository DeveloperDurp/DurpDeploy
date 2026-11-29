package agentserver

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/http"

	"durpdeploy/internal/db"
	"durpdeploy/internal/events"
	"durpdeploy/internal/repository"
	"durpdeploy/internal/runner"

	agentproto "github.com/DeveloperDurp/durpdeploy-agent/protocol"
)

func (s *Server) Heartbeat(w http.ResponseWriter, r *http.Request) {
	request, ok := decodeRequest[agentproto.HeartbeatRequest](w, r)
	if !ok {
		return
	}
	deploymentID, ok := deploymentID(w, r)
	if !ok {
		return
	}
	agentID, _ := AgentIDFromContext(r.Context())
	claim := repository.RemoteLifecycleClaim{
		DeploymentID:   deploymentID,
		AgentID:        string(agentID),
		ClaimTokenHash: claimTokenHash(request.ClaimToken),
	}
	result, handled, err := s.repository.HeartbeatRemoteStep(r.Context(), claim)
	if err == nil && !handled {
		result, err = s.repository.HeartbeatRemoteDeployment(r.Context(), claim)
	}
	if !writeLifecycleStatus(w, err) {
		return
	}
	writeJSON(w, agentproto.HeartbeatResponse{
		CancelRequested: result.CancelRequested,
		ServerPins: []agentproto.CertificateFingerprint{
			agentproto.CertificateFingerprint(s.identity.Fingerprint.String()),
		},
	})
}

func (s *Server) Logs(w http.ResponseWriter, r *http.Request) {
	request, ok := decodeLogBatch(w, r)
	if !ok {
		return
	}
	deploymentID, ok := deploymentID(w, r)
	if !ok {
		return
	}
	agentID, _ := AgentIDFromContext(r.Context())
	claim := repository.RemoteLifecycleClaim{
		DeploymentID:   deploymentID,
		AgentID:        string(agentID),
		ClaimTokenHash: claimTokenHash(request.ClaimToken),
	}
	scrubber, err := s.remoteLogScrubber(r.Context(), deploymentID)
	if !writeLifecycleStatus(w, err) {
		return
	}
	events := make([]repository.RemoteLogEvent, len(request.Events))
	for _, event := range request.Events {
		if event.Sequence < 0 {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
	}
	for index, event := range request.Events {
		events[index] = repository.RemoteLogEvent{
			Sequence: int64(event.Sequence),
			Line:     event.Line,
		}
	}
	inserted, handled, err := s.repository.AppendRemoteStepLogs(
		r.Context(), claim, events, scrubber,
	)
	if err == nil && !handled {
		inserted, err = s.repository.AppendRemoteDeploymentLogs(
			r.Context(), claim, events, scrubber,
		)
	}
	if !writeLifecycleStatus(w, err) {
		return
	}
	if s.broker != nil {
		for _, log := range inserted {
			s.broker.Broadcast(deploymentID, log.Line)
		}
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) Result(w http.ResponseWriter, r *http.Request) {
	request, ok := decodeRequest[agentproto.ResultRequest](w, r)
	if !ok {
		return
	}
	deploymentID, ok := deploymentID(w, r)
	if !ok {
		return
	}
	result, ok := s.finishTerminalRequest(
		w, r, deploymentID, request.ClaimToken, string(request.State),
	)
	if !ok {
		return
	}
	if result.Changed {
		s.publishRemoteResult(r, result)
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) Cancelled(w http.ResponseWriter, r *http.Request) {
	request, ok := decodeRequest[agentproto.CancelledRequest](w, r)
	if !ok {
		return
	}
	deploymentID, ok := deploymentID(w, r)
	if !ok {
		return
	}
	if _, ok := s.finishTerminalRequest(
		w, r, deploymentID, request.ClaimToken, "cancelled",
	); !ok {
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) finishTerminalRequest(
	w http.ResponseWriter,
	r *http.Request,
	deploymentID int64,
	token agentproto.ClaimToken,
	state string,
) (repository.RemoteTerminalResult, bool) {
	agentID, _ := AgentIDFromContext(r.Context())
	claim := repository.RemoteLifecycleClaim{
		DeploymentID:   deploymentID,
		AgentID:        string(agentID),
		ClaimTokenHash: claimTokenHash(token),
	}
	scrubber, err := s.remoteLogScrubber(r.Context(), deploymentID)
	if !writeLifecycleStatus(w, err) {
		return repository.RemoteTerminalResult{}, false
	}
	inserted, handled, err := s.repository.FinishRemoteStepWithLogs(
		r.Context(), claim, state, scrubber,
	)
	result := repository.RemoteTerminalResult{}
	if err == nil && !handled {
		inserted, result, err = s.repository.FinishRemoteDeploymentWithLogs(
			r.Context(), claim, state, scrubber,
		)
	}
	if !writeLifecycleStatus(w, err) {
		return repository.RemoteTerminalResult{}, false
	}
	s.broadcastLogs(deploymentID, inserted)
	return result, true
}

func (s *Server) remoteLogScrubber(
	ctx context.Context,
	deploymentID int64,
) (*runner.Scrubber, error) {
	deployment, err := s.repository.Queries.GetDeployment(ctx, deploymentID)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, repository.ErrRemoteLifecycleConflict
		}
		return nil, err
	}
	variables, err := s.repository.ListDeploymentVariables(
		ctx, deployment.ID,
	)
	if err != nil {
		return nil, err
	}
	resolved, err := runner.ResolveReleaseVariables(
		variables, deployment.EnvironmentID,
	)
	if err != nil {
		return nil, err
	}
	secrets := make([]string, 0, len(resolved))
	for _, variable := range resolved {
		if variable.Secret && variable.Value != "" {
			secrets = append(secrets, variable.Value)
		}
	}
	return s.repository.NewScrubber(secrets), nil
}

func (s *Server) broadcastLogs(
	deploymentID int64,
	logs []db.DeploymentLog,
) {
	if s.broker == nil {
		return
	}
	for _, log := range logs {
		s.broker.Broadcast(deploymentID, log.Line)
	}
}

func (s *Server) publishRemoteResult(
	r *http.Request,
	result repository.RemoteTerminalResult,
) {
	if s.eventBus == nil {
		return
	}
	typ := events.DeploymentSucceeded
	message := fmt.Sprintf(
		"Deployment #%d succeeded on %s",
		result.DeploymentID,
		result.EnvironmentName,
	)
	if result.State != "succeeded" {
		typ = events.DeploymentFailed
		message = fmt.Sprintf(
			"Deployment #%d failed on %s",
			result.DeploymentID,
			result.EnvironmentName,
		)
		if result.State == "cleanup_unconfirmed" {
			message = fmt.Sprintf(
				"Deployment #%d container cleanup is unconfirmed on %s; restore agent runtime access",
				result.DeploymentID,
				result.EnvironmentName,
			)
		}
	}
	s.eventBus.Publish(r.Context(), events.Event{
		Type:          typ,
		DeploymentID:  result.DeploymentID,
		ProjectID:     result.ProjectID,
		EnvironmentID: result.EnvironmentID,
		Message:       message,
	})
}
