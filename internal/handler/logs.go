package handler

import (
	"encoding/json"
	"net/http"
	"strconv"

	"durpdeploy/internal/httpstream"
	"durpdeploy/internal/repository"
	"durpdeploy/internal/runner"
	"github.com/go-chi/chi/v5"
)

const errInvalidDeploymentID = "Invalid deployment ID"

type LogHandler struct {
	broker *runner.LogBroker
	repo   *repository.Repository
}

func NewLogHandler(
	broker *runner.LogBroker,
	repo *repository.Repository,
) *LogHandler {
	return &LogHandler{broker: broker, repo: repo}
}

type webLogEntry struct {
	ID               int64  `json:"id,string"`
	Line             string `json:"line"`
	Step             string `json:"step"`
	StepIndex        *int64 `json:"step_index"`
	State            string `json:"state,omitempty"`
	CreatedAt        int64  `json:"created_at"`
	DisplayTimestamp string `json:"display_timestamp"`
	Truncated        bool   `json:"truncated,omitempty"`
}

type webLogPage struct {
	Items         []webLogEntry `json:"items"`
	NextBefore    int64         `json:"next_before,string"`
	LastID        int64         `json:"last_id,string"`
	Limit         int64         `json:"limit"`
	Before        int64         `json:"before,string"`
	ByteLimit     int           `json:"byte_limit"`
	LineByteLimit int           `json:"line_byte_limit"`
}

func (h *LogHandler) Page(w http.ResponseWriter, r *http.Request) {
	deploymentID, err := strconv.ParseInt(chi.URLParam(r, "id"), 10, 64)
	if err != nil {
		http.Error(w, errInvalidDeploymentID, http.StatusBadRequest)
		return
	}
	before, err := LogPageCursor(r)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	stepIndex, err := LogPageStepIndex(r)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	page, err := h.repo.ReadLogPageForStep(
		r.Context(),
		deploymentID,
		before,
		stepIndex,
	)
	if err != nil {
		http.Error(w, "Cannot read log page", http.StatusInternalServerError)
		return
	}
	items := make([]webLogEntry, len(page.Items))
	for i, row := range page.Items {
		event := httpstream.StepLogFromRow(row.DeploymentLog)
		items[i] = webLogEntry{
			ID:               event.ID,
			Line:             event.Line,
			Step:             event.Step,
			StepIndex:        event.StepIndex,
			State:            event.State,
			CreatedAt:        event.CreatedAt,
			DisplayTimestamp: event.DisplayTimestamp,
			Truncated:        row.Truncated,
		}
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	_ = json.NewEncoder(w).Encode(webLogPage{
		Items:         items,
		NextBefore:    page.NextBefore,
		LastID:        page.LastID,
		Limit:         page.Limit,
		Before:        page.Before,
		ByteLimit:     page.ByteLimit,
		LineByteLimit: page.LineByteLimit,
	})
}

func (h *LogHandler) StreamLogs(w http.ResponseWriter, r *http.Request) {
	idStr := chi.URLParam(r, "id")
	deploymentID, err := strconv.ParseInt(idStr, 10, 64)
	if err != nil {
		http.Error(w, errInvalidDeploymentID, http.StatusBadRequest)
		return
	}
	h.streamDeploymentLogs(w, r, deploymentID)
}

func (h *LogHandler) streamDeploymentLogs(
	w http.ResponseWriter,
	r *http.Request,
	deploymentID int64,
) {
	if r.URL.Query().Get("format") == "structured" {
		httpstream.StreamStepLogs(w, r, h.repo, h.broker, deploymentID)
		return
	}
	httpstream.StreamTextLogs(w, r, h.repo, h.broker, deploymentID, false)
}

func (h *LogHandler) ExportLogs(w http.ResponseWriter, r *http.Request) {
	idStr := chi.URLParam(r, "id")
	deploymentID, err := strconv.ParseInt(idStr, 10, 64)
	if err != nil {
		http.Error(w, errInvalidDeploymentID, http.StatusBadRequest)
		return
	}

	h.exportDeploymentLogs(w, r, deploymentID)
}

func (h *LogHandler) exportDeploymentLogs(
	w http.ResponseWriter,
	r *http.Request,
	deploymentID int64,
) {
	httpstream.ExportTextLogs(w, r, h.repo, deploymentID,
		func(status int, message string) {
			http.Error(w, message, status)
		})
}
