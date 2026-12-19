//go:build e2e && packagebrowser

package api_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"durpdeploy/internal/db"
	"durpdeploy/internal/repository"
)

func TestLogFollowingDiagnosticsNegativeControls(t *testing.T) {
	cases := []struct {
		name               string
		persistSecond      bool
		streamSecond       bool
		streamLaterOnly    bool
		rejectDOMInsertion bool
		wantClass          string
		wantMinSSEMaxID    int64
		wantConsoleError   bool
		wantException      bool
	}{
		{
			name:          "suppressed_producer_output",
			persistSecond: false,
			wantClass:     "missing_in_api",
		},
		{
			name:          "withheld_sse_delivery",
			persistSecond: true,
			wantClass:     "persisted_not_streamed",
		},
		{
			name:            "skipped_sse_id_with_later_event",
			persistSecond:   true,
			streamLaterOnly: true,
			wantClass:       "persisted_not_streamed",
			wantMinSSEMaxID: 3,
		},
		{
			name:               "rejected_dom_insertion",
			persistSecond:      true,
			streamSecond:       true,
			rejectDOMInsertion: true,
			wantClass:          "streamed_not_rendered",
			wantMinSSEMaxID:    2,
			wantConsoleError:   true,
			wantException:      true,
		},
	}

	b := startPackageBrowser(t)
	b.call(t, "Runtime.enable", struct{}{}, &struct{}{})
	cdp := newLogFollowingCDPRecorder(b.session)
	b.wire.observer = cdp.observe
	t.Cleanup(func() { b.wire.observer = nil })

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cdp.reset()
			b.wire.events = nil
			const secretMarker = "DO-NOT-LEAK-SECRET-TOKEN"
			server := newLogFollowingControlServer(
				t,
				tc.persistSecond,
				tc.streamSecond,
				tc.streamLaterOnly,
				tc.rejectDOMInsertion,
				secretMarker,
			)
			b.navigateBackTest(t, server.URL+"/deployments/1")
			if tc.streamSecond || tc.streamLaterOnly {
				b.wait(t, `window.controlReceivedSSE === true`)
			}
			// Simulate the failing browser assertion for second-live-.
			if string(
				b.evaluate(
					t,
					`document.querySelector('[x-bind="logFollowing"]').textContent.includes('second-live-')`,
				),
			) != "false" {
				t.Fatal("negative control unexpectedly rendered second-live-")
			}
			f := logFollowingBrowserFixture{
				b:     b,
				cdp:   cdp,
				base:  server.URL,
				token: "control-token",
			}
			diag, gotClass := f.collectFailureDiagnostics(
				t,
				tc.name,
				"/api/v1/deployments/1/logs",
				"second-live-",
				true,
			)
			if gotClass != tc.wantClass {
				t.Fatalf(
					"classification = %q, want %q (diag=%+v)",
					gotClass, tc.wantClass, diag,
				)
			}
			if diag.APIStatus != "running" {
				t.Fatalf("APIStatus = %q, want running", diag.APIStatus)
			}
			if !diag.APILogComplete {
				t.Fatal("expected complete API log scan")
			}
			if tc.wantMinSSEMaxID > 0 &&
				diag.CDP.SSEMaxID < tc.wantMinSSEMaxID {
				t.Fatalf(
					"CDP SSEMaxID = %d, want >= %d",
					diag.CDP.SSEMaxID, tc.wantMinSSEMaxID,
				)
			}
			if tc.wantConsoleError && diag.CDP.ConsoleErrors < 1 {
				t.Fatalf(
					"CDP ConsoleErrors = %d, want >= 1",
					diag.CDP.ConsoleErrors,
				)
			}
			if tc.wantException && diag.CDP.RuntimeExceptions < 1 {
				t.Fatalf(
					"CDP RuntimeExceptions = %d, want >= 1",
					diag.CDP.RuntimeExceptions,
				)
			}
			// Consumed diagnostic events must not grow wire.events.
			for _, queued := range b.wire.events {
				switch queued.Method {
				case "Network.eventSourceMessageReceived",
					"Runtime.consoleAPICalled",
					"Runtime.exceptionThrown":
					t.Fatalf(
						"diagnostic CDP event %s leaked into wire.events",
						queued.Method,
					)
				}
			}
			// Neither SSE payloads nor console/exception text may leak secrets.
			encoded, err := json.Marshal(diag)
			if err != nil {
				t.Fatalf("marshal diagnostics: %v", err)
			}
			if strings.Contains(string(encoded), secretMarker) {
				t.Fatalf("diagnostics leaked secret sentinel: %s", encoded)
			}
			if diag.ScreenshotPath == "" {
				t.Fatal("expected failure screenshot path")
			}
			raw, err := os.ReadFile(diag.ScreenshotPath)
			if err != nil {
				t.Fatalf("read failure screenshot: %v", err)
			}
			if !bytes.HasPrefix(raw, []byte("\x89PNG\r\n\x1a\n")) {
				t.Fatalf("failure screenshot is not PNG (%d bytes)", len(raw))
			}
		})
	}
}

func TestClassifyLogFollowingFailureMatrix(t *testing.T) {
	idOne := "1"
	idTwo := "2"
	idTen := "10"
	bottomOffscreen := 1200.0
	tests := []struct {
		name            string
		marker          string
		expectFollowing bool
		diag            logFollowingDiagnostics
		want            string
	}{
		{
			name:            "missing_in_api",
			marker:          "second-live-",
			expectFollowing: true,
			diag: logFollowingDiagnostics{
				APILogComplete: true,
				APIMarkers:     map[string]int64{"second-live-": 0},
			},
			want: "missing_in_api",
		},
		{
			name:            "diagnostics_incomplete_truncated_preview",
			marker:          "wrapped-tail-end",
			expectFollowing: true,
			diag: logFollowingDiagnostics{
				APILogComplete:  true,
				APILogTruncated: 1,
				APIMarkers:      map[string]int64{"wrapped-tail-end": 0},
			},
			want: "diagnostics_incomplete",
		},
		{
			name:            "diagnostics_incomplete_scan",
			marker:          "second-live-",
			expectFollowing: true,
			diag: logFollowingDiagnostics{
				APILogComplete: false,
				APIMarkers:     map[string]int64{"second-live-": 0},
			},
			want: "diagnostics_incomplete",
		},
		{
			name:            "browser_state_unavailable",
			marker:          "second-live-",
			expectFollowing: true,
			diag: logFollowingDiagnostics{
				APILogComplete:   true,
				APIMarkers:       map[string]int64{"second-live-": 2},
				BrowserAvailable: false,
			},
			want: "browser_state_unavailable",
		},
		{
			name:            "trimmed_from_dom",
			marker:          "first-live-9",
			expectFollowing: true,
			diag: logFollowingDiagnostics{
				APILogComplete:   true,
				APIMarkers:       map[string]int64{"first-live-9": 2},
				BrowserAvailable: true,
				Browser: logFollowingBrowserState{
					LastID:      &idTen,
					OldestRowID: &idTen,
					Markers:     map[string]*string{"first-live-9": nil},
				},
			},
			want: "trimmed_from_dom",
		},
		{
			name:            "persisted_not_streamed_despite_later_sse_id",
			marker:          "second-live-",
			expectFollowing: true,
			diag: logFollowingDiagnostics{
				APILogComplete:   true,
				APIMarkers:       map[string]int64{"second-live-": 2},
				BrowserAvailable: true,
				Browser: logFollowingBrowserState{
					LastID:      &idTen,
					OldestRowID: &idOne,
					Markers:     map[string]*string{"second-live-": nil},
				},
				CDP: logFollowingCDPSnapshot{
					SSEMaxID:  10,
					sseLogIDs: map[int64]struct{}{3: {}, 10: {}},
				},
			},
			want: "persisted_not_streamed",
		},
		{
			name:            "streamed_not_rendered",
			marker:          "second-live-",
			expectFollowing: true,
			diag: logFollowingDiagnostics{
				APILogComplete:   true,
				APIMarkers:       map[string]int64{"second-live-": 2},
				BrowserAvailable: true,
				Browser: logFollowingBrowserState{
					LastID:      &idOne,
					OldestRowID: &idOne,
					Markers:     map[string]*string{"second-live-": nil},
				},
				CDP: logFollowingCDPSnapshot{
					SSEMaxID:  2,
					sseLogIDs: map[int64]struct{}{2: {}},
				},
			},
			want: "streamed_not_rendered",
		},
		{
			name:            "specific_marker_missing_while_earlier_present",
			marker:          "first-live-24",
			expectFollowing: false,
			diag: logFollowingDiagnostics{
				APILogComplete: true,
				APIMarkers: map[string]int64{
					"first-live-9":  2,
					"first-live-24": 0,
				},
				BrowserAvailable: true,
				Browser: logFollowingBrowserState{
					Following: false,
					Markers: map[string]*string{
						"first-live-9":  &idTwo,
						"first-live-24": nil,
					},
				},
			},
			want: "missing_in_api",
		},
		{
			name:            "intentionally_paused_other_assertion",
			marker:          "first-live-24",
			expectFollowing: false,
			diag: logFollowingDiagnostics{
				APILogComplete:   true,
				APIMarkers:       map[string]int64{"first-live-24": 2},
				BrowserAvailable: true,
				Browser: logFollowingBrowserState{
					LastID:           &idTwo,
					OldestRowID:      &idOne,
					Following:        false,
					VisibleEndBottom: &bottomOffscreen,
					ViewportHeight:   900,
					Markers: map[string]*string{
						"first-live-24": &idTwo,
					},
				},
			},
			want: "other_assertion",
		},
		{
			name:            "rendered_not_followed",
			marker:          "second-live-",
			expectFollowing: true,
			diag: logFollowingDiagnostics{
				APILogComplete:   true,
				APIMarkers:       map[string]int64{"second-live-": 2},
				BrowserAvailable: true,
				Browser: logFollowingBrowserState{
					LastID:           &idTwo,
					OldestRowID:      &idOne,
					Following:        false,
					VisibleEndBottom: &bottomOffscreen,
					ViewportHeight:   900,
					Markers: map[string]*string{
						"second-live-": &idTwo,
					},
				},
			},
			want: "rendered_not_followed",
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := classifyLogFollowingFailure(
				tc.diag, tc.marker, tc.expectFollowing,
			); got != tc.want {
				t.Fatalf("got %q, want %q", got, tc.want)
			}
		})
	}
}

func newLogFollowingControlServer(
	t *testing.T,
	persistSecond, streamSecond, streamLaterOnly, rejectDOMInsertion bool,
	secretMarker string,
) *httptest.Server {
	t.Helper()
	done := make(chan struct{})
	mux := http.NewServeMux()
	mux.HandleFunc("/api/v1/deployments/1", func(
		w http.ResponseWriter, r *http.Request,
	) {
		if r.Header.Get("Authorization") != "Bearer control-token" {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"status": "running", "queue_position": 0,
		})
	})
	mux.HandleFunc("/api/v1/deployments/1/logs/page", func(
		w http.ResponseWriter, r *http.Request,
	) {
		if r.Header.Get("Authorization") != "Bearer control-token" {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		items := []repository.LogPreview{
			{DeploymentLog: db.DeploymentLog{ID: 1, Line: "initial-549"}},
		}
		lastID := int64(1)
		if persistSecond {
			items = append(items, repository.LogPreview{
				DeploymentLog: db.DeploymentLog{ID: 2, Line: "second-live-0"},
			})
			lastID = 2
		}
		if streamLaterOnly {
			items = append(items, repository.LogPreview{
				DeploymentLog: db.DeploymentLog{ID: 3, Line: "later-line-3"},
			})
			lastID = 3
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(repository.LogPage{
			Items: items, LastID: lastID, NextBefore: 0,
		})
	})
	mux.HandleFunc("/deployments/1/stream", func(
		w http.ResponseWriter, r *http.Request,
	) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.Header().Set("Cache-Control", "no-cache")
		flusher, ok := w.(http.Flusher)
		if !ok {
			http.Error(w, "no flusher", http.StatusInternalServerError)
			return
		}
		_, _ = fmt.Fprint(w, ": connected\n\n")
		if streamSecond {
			_, _ = fmt.Fprintf(
				w,
				"event: log\nid: 2\ndata: {\"line\":\"second-live-0 %s\"}\n\n",
				secretMarker,
			)
		}
		if streamLaterOnly {
			_, _ = fmt.Fprintf(
				w,
				"event: log\nid: 3\ndata: {\"line\":\"later-line-3 %s\"}\n\n",
				secretMarker,
			)
		}
		flusher.Flush()
		select {
		case <-r.Context().Done():
		case <-done:
		}
	})
	mux.HandleFunc("/deployments/1", func(
		w http.ResponseWriter, _ *http.Request,
	) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = fmt.Fprintf(w, `<!doctype html>
<html><body>
<h1>Control</h1>
<div x-bind="logFollowing">
  <button data-follow-logs>Follow logs</button>
  <details data-step-index="0" open>
    <div data-log-id="1">initial-549</div>
  </details>
</div>
<script>
window.controlState = {
  followingLogs: true,
  logUpdate: null,
  lastID: "1",
  source: null
};
window.Alpine = { $data: () => window.controlState };
window.controlReceivedSSE = false;
const source = new EventSource('/deployments/1/stream');
window.controlState.source = source;
source.addEventListener('log', event => {
  if (%t) {
    console.error(%q);
    setTimeout(() => { throw new Error(%q); }, 0);
    setTimeout(() => { window.controlReceivedSSE = true; }, 0);
    return;
  }
  const entry = JSON.parse(event.data);
  const row = document.createElement('div');
  row.dataset.logId = event.lastEventId;
  row.textContent = entry.line;
  document.querySelector('[data-step-index="0"]').append(row);
  window.controlState.lastID = event.lastEventId;
  window.controlReceivedSSE = true;
});
</script>
</body></html>`, rejectDOMInsertion, secretMarker, secretMarker)
	})
	server := httptest.NewServer(mux)
	t.Cleanup(func() {
		close(done)
		server.CloseClientConnections()
		server.Close()
	})
	return server
}
