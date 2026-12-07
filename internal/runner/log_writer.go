package runner

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"

	"durpdeploy/internal/db"
	"durpdeploy/internal/repository"
)

var errPendingLogLimit = errors.New("pending log output exceeded safety limit")

type broadcastWriter struct {
	broker        *LogBroker
	repo          *repository.Repository
	deploymentID  int64
	stepName      string
	stepIndex     sql.NullInt64
	ctx           context.Context
	buf           bytes.Buffer
	scrubber      *Scrubber
	cancelAttempt context.CancelFunc
	outputFailed  bool
}

// Write buffers output and scrubs everything up to the last newline before
// broadcasting/persisting it. Scrubbing the whole buffer (instead of a single
// line at a time) lets the Scrubber catch secrets that span multiple Write
// calls or contain embedded newlines (e.g. a multi-line SSH key).
func (w *broadcastWriter) Write(p []byte) (n int, err error) {
	if w.outputFailed {
		return 0, errPendingLogLimit
	}
	if int64(
		len(p),
	) > w.repo.ResourceLimits().Logs.PendingBytes-int64(
		w.buf.Len(),
	) {
		w.outputFailed = true
		w.buf.Reset()
		if w.cancelAttempt != nil {
			w.cancelAttempt()
		}
		if err := w.writeLine(errPendingLogLimit.Error(), ""); err != nil {
			return 0, errors.Join(errPendingLogLimit, err)
		}
		return 0, errPendingLogLimit
	}
	w.buf.Write(p)
	data := w.buf.Bytes()
	safeEnd := len(data) - w.scrubber.PendingBytes(string(data))
	lastNL := bytes.LastIndexByte(data[:safeEnd], '\n')
	for lastNL >= 0 {
		pending := w.scrubber.PendingBytes(string(data[:lastNL+1]))
		if pending == 0 {
			break
		}
		lastNL = bytes.LastIndexByte(data[:lastNL+1-pending], '\n')
	}
	if lastNL == -1 {
		return len(p), nil
	}

	toScrub := string(data[:lastNL+1])
	scrubbed := w.scrubber.Scrub(toScrub)

	lines := strings.Split(strings.TrimSuffix(scrubbed, "\n"), "\n")
	w.buf.Next(lastNL + 1)
	if err := w.writeLines(lines, ""); err != nil {
		return len(p), err
	}

	return len(p), nil
}

func (w *broadcastWriter) Flush() {
	if w.outputFailed {
		return
	}
	remaining := w.buf.String()
	if remaining != "" {
		remaining = w.scrubber.Scrub(remaining)
		if err := w.writeLine(remaining, ""); err != nil {
			slog.Error("persist deployment output", "error", err)
		}
		w.buf.Reset()
	}
}

func (w *broadcastWriter) state(state string) error {
	return w.writeLine(fmt.Sprintf("Step %s.", state), state)
}

func (w *broadcastWriter) finishState(result error, cancelled bool) {
	state := "succeeded"
	if errors.Is(result, errContainerCleanup) {
		state = "failed"
	} else if cancelled {
		state = "cancelled"
	} else if result != nil {
		state = "failed"
	}
	if err := w.state(state); err != nil {
		slog.Error("persist deployment step state", "error", err)
	}
}

func (w *broadcastWriter) failStaging(result error, cancelled bool) error {
	_, err := fmt.Fprintf(w,
		"step %q: staging failed before execution: %v\n", w.stepName, result)
	w.Flush()
	w.finishState(result, cancelled)
	return err
}

func (w *broadcastWriter) writeLine(line, state string) error {
	return w.writeLines([]string{line}, state)
}

func (w *broadcastWriter) logParams(
	state string,
) db.CreateStepDeploymentLogParams {
	return db.CreateStepDeploymentLogParams{
		DeploymentID: w.deploymentID,
		StepName:     sql.NullString{String: w.stepName, Valid: true},
		StepIndex:    w.stepIndex,
		StepState:    sql.NullString{String: state, Valid: state != ""},
	}
}

// A complete diagnostic can share another writer's transaction. Leave partial
// secrets, pending bytes and output-limit failures to Write and Flush.
func (w *broadcastWriter) completeDiagnostic(raw string) (string, bool) {
	if w.outputFailed || w.buf.Len() != 0 ||
		int64(len(raw)) > w.repo.ResourceLimits().Logs.PendingBytes ||
		w.scrubber.PendingBytes(raw) != 0 {
		return "", false
	}
	line := strings.TrimSuffix(w.scrubber.Scrub(raw), "\n")
	return line, !strings.Contains(line, "\n")
}

func (w *broadcastWriter) writeLines(lines []string, state string) error {
	// ponytail: batch only available lines; add timed coalescing if small
	// writes dominate. Single-line output still commits immediately.
	for batch := range slices.Chunk(lines, 100) {
		err := w.repo.CreateStepDeploymentLogs(
			w.ctx,
			w.logParams(state),
			batch,
		)
		if err != nil {
			return err
		}
		for _, line := range batch {
			w.broker.Broadcast(w.deploymentID, line)
		}
	}
	return nil
}
