//go:build e2e && packagebrowser

package api_test

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"durpdeploy/internal/db"
	"durpdeploy/internal/repository"
	"github.com/google/uuid"
)

var logFollowingMarkers = [...]string{
	"initial-2049", "first-live-9", "first-live-24", "first-live-39",
	"second-live-", "wrapped-tail-end", "final-follow-marker",
}

const logFollowingScript = `
gate() {
    local deadline=$((SECONDS + $2))
    while [[ ! -f /tmp/log-following-$1 ]]; do
        ((SECONDS < deadline)) || return 1
        sleep 0.05
    done
}
phase() {
    if ((gated)) && ! gate "$1" 60; then
        printf 'Log following phase timed out: %s\n' "$1" >&2
        exit 1
    fi
}
emit() {
    local i
    phase "$1"
    for ((i=$3; i<$4; i++)); do
        echo "$2-$i"
        if ((!gated)); then sleep 0.15; fi
    done
}
gated=0
`

func TestLogFollowingBrowserE2E(t *testing.T) {
	base := strings.TrimRight(os.Getenv("DURPDEPLOY_LIVE_BASE"), "/")
	session := os.Getenv("DURPDEPLOY_LIVE_SESSION")
	token := os.Getenv("DURPDEPLOY_LIVE_API_TOKEN")
	namespace := os.Getenv("DURPDEPLOY_LIVE_CONTAINER_NAMESPACE")
	if base == "" {
		f := newArtifactE2E(t)
		base, session, token = f.baseURL, f.session, f.token
		namespace = os.Getenv("DURPDEPLOY_CONTAINER_NAMESPACE")
	}
	if session == "" || token == "" {
		t.Fatal("log following requires its test session and API token")
	}
	b := startLivePackageBrowser(t, base)
	b.call(t, "Runtime.enable", struct{}{}, &struct{}{})
	cdp := newLogFollowingCDPRecorder(b.session)
	b.wire.observer = cdp.observe
	t.Cleanup(func() { b.wire.observer = nil })
	b.setStepLogSession(t, base, session)
	b.navigateBackTest(t, base+"/")
	api := func(t *testing.T, method, path string, body any, want int, target any) {
		t.Helper()
		input, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		var response struct {
			Status int
			Body   json.RawMessage
		}
		decodeStepLogTest(t, b.evaluate(t, fmt.Sprintf(`(async () => {
 const response = await fetch(%q, {method:%q,
 headers:{Authorization:%q,'Content-Type':'application/json'},
 body:%s === null ? undefined : JSON.stringify(%s)});
 return {Status:response.status,Body:await response.json()};
})()`, path, method, "Bearer "+token, input, input)), &response)
		if response.Status != want {
			t.Fatalf("%s %s: %d, want %d: %s",
				method, path, response.Status, want, response.Body)
		}
		if target != nil {
			decodeStepLogTest(t, response.Body, target)
		}
	}
	var project struct{ ID int64 }
	api(t, "POST", "/api/v1/projects", map[string]string{
		"name": "Log following " + uuid.NewString(),
	}, 201, &project)
	var environment struct{ ID int64 }
	if id := os.Getenv("DURPDEPLOY_LIVE_ENV_ID"); id != "" {
		api(t, "GET", "/api/v1/environments/"+id, nil, 200, &environment)
	} else {
		api(t, "POST", "/api/v1/environments", map[string]string{
			"name": "Log following " + uuid.NewString(),
		}, 201, &environment)
	}
	projectPath := fmt.Sprintf("/api/v1/projects/%d", project.ID)
	runtime := os.Getenv("DURPDEPLOY_CONTAINER_RUNTIME")
	script := logFollowingScript
	if (runtime == "docker" || runtime == "podman") && namespace != "" {
		// The driver opts in before navigation. Manual reruns use paced output.
		script += "if gate start 8; then gated=1; fi\n"
	} else {
		namespace = ""
	}
	steps := []map[string]string{
		{
			"name": "First output",
			"script_body": script + `
for ((i=0; i<2050; i++)); do echo "initial-$i"; done
emit follow first-live 0 10
emit trim first-live 10 25
emit hidden first-live 25 40
emit transition first-live 40 100`,
			"container_image": e2eBashImage(),
		},
		{
			"name": "Second output",
			"script_body": script + `
printf 'second-live-0'
printf ' line-%03d' {1..80}
printf '\n'
if ((!gated)); then sleep 0.15; fi
emit closed second-live 1 13
emit wrapped second-live 13 80
printf '%s\n' '` + strings.Repeat(
				"wrapped-tail ",
				600,
			) + `wrapped-tail-end'
phase finish
if ((!gated)); then sleep 8; fi
echo final-follow-marker`,
			"container_image": e2eBashImage(),
		},
	}
	for _, step := range steps {
		api(t, "POST", projectPath+"/steps", step, 201, nil)
	}
	var release db.Release
	api(t, "POST", projectPath+"/releases", map[string]string{
		"version": "log-following",
	}, 201, &release)
	var saved deletionRunbook
	api(t, "POST", projectPath+"/runbooks", map[string]any{
		"name": "Log following", "steps": steps,
	}, 201, &saved)

	f := logFollowingBrowserFixture{
		b: b, cdp: cdp, base: base, api: api, token: token,
		runtime: runtime, namespace: namespace,
		projectID: project.ID, environmentID: environment.ID,
		releaseID: release.ID, runbookID: saved.Runbook.ID,
	}
	for _, kind := range []string{"deployment", "runbook"} {
		// A failed case can still own the shared environment queue.
		if !t.Run(kind, func(t *testing.T) { f.check(t, kind) }) {
			return
		}
	}
}

type logFollowingBrowserFixture struct {
	b             *packageBrowser
	cdp           *logFollowingCDPRecorder
	base          string
	api           func(*testing.T, string, string, any, int, any)
	token         string
	runtime       string
	namespace     string
	projectID     int64
	environmentID int64
	releaseID     int64
	runbookID     int64
}

const maxRecordedSSELogIDs = 2048

type logFollowingCDPSnapshot struct {
	SSETotal           int                `json:"sse_total"`
	SSELog             int                `json:"sse_log"`
	SSEComplete        int                `json:"sse_complete"`
	SSEFirstID         int64              `json:"sse_first_id"`
	SSELastID          int64              `json:"sse_last_id"`
	SSEMaxID           int64              `json:"sse_max_id"`
	SSETailIDs         []int64            `json:"sse_tail_ids"`
	SSELogIDsOverflow  bool               `json:"sse_log_ids_overflow,omitempty"`
	ConsoleErrors      int                `json:"console_errors"`
	RuntimeExceptions  int                `json:"runtime_exceptions"`
	ExceptionLocations []string           `json:"exception_locations"`
	sseLogIDs          map[int64]struct{} `json:"-"`
}

func (s logFollowingCDPSnapshot) hasSSELogID(id int64) bool {
	if id <= 0 {
		return false
	}
	_, ok := s.sseLogIDs[id]
	return ok
}

type logFollowingCDPRecorder struct {
	mu       sync.Mutex
	session  string
	snapshot logFollowingCDPSnapshot
}

func newLogFollowingCDPRecorder(session string) *logFollowingCDPRecorder {
	return &logFollowingCDPRecorder{session: session}
}

func (r *logFollowingCDPRecorder) reset() {
	if r == nil {
		return
	}
	r.mu.Lock()
	r.snapshot = logFollowingCDPSnapshot{}
	r.mu.Unlock()
}

func (r *logFollowingCDPRecorder) current() logFollowingCDPSnapshot {
	if r == nil {
		return logFollowingCDPSnapshot{}
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	out := r.snapshot
	if len(r.snapshot.SSETailIDs) > 0 {
		out.SSETailIDs = append([]int64(nil), r.snapshot.SSETailIDs...)
	}
	if len(r.snapshot.ExceptionLocations) > 0 {
		out.ExceptionLocations = append(
			[]string(nil), r.snapshot.ExceptionLocations...,
		)
	}
	if len(r.snapshot.sseLogIDs) > 0 {
		out.sseLogIDs = make(map[int64]struct{}, len(r.snapshot.sseLogIDs))
		for id := range r.snapshot.sseLogIDs {
			out.sseLogIDs[id] = struct{}{}
		}
	}
	return out
}

func (r *logFollowingCDPRecorder) observe(
	method, session string, params json.RawMessage,
) bool {
	if r == nil || (r.session != "" && session != r.session) {
		return false
	}
	switch method {
	case "Network.eventSourceMessageReceived":
		var event struct {
			EventName string `json:"eventName"`
			EventID   string `json:"eventId"`
		}
		if json.Unmarshal(params, &event) == nil {
			r.recordSSE(event.EventName, event.EventID)
		}
		return true
	case "Runtime.consoleAPICalled":
		var call struct {
			Type string `json:"type"`
		}
		if json.Unmarshal(params, &call) == nil &&
			(call.Type == "error" || call.Type == "assert") {
			r.mu.Lock()
			r.snapshot.ConsoleErrors++
			r.mu.Unlock()
		}
		return true
	case "Runtime.exceptionThrown":
		var thrown struct {
			Details struct {
				URL          string `json:"url"`
				LineNumber   int    `json:"lineNumber"`
				ColumnNumber int    `json:"columnNumber"`
			} `json:"exceptionDetails"`
		}
		if json.Unmarshal(params, &thrown) == nil {
			location := sanitizeCDPLocation(
				thrown.Details.URL,
				thrown.Details.LineNumber,
				thrown.Details.ColumnNumber,
			)
			r.mu.Lock()
			r.snapshot.RuntimeExceptions++
			if location != "" {
				r.snapshot.ExceptionLocations = appendBounded(
					r.snapshot.ExceptionLocations, location, 5,
				)
			}
			r.mu.Unlock()
		}
		return true
	}
	return false
}

func (r *logFollowingCDPRecorder) recordSSE(eventName, eventID string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.snapshot.SSETotal++
	isLog := false
	switch eventName {
	case "", "log":
		r.snapshot.SSELog++
		isLog = true
	case "complete":
		r.snapshot.SSEComplete++
	}
	id, err := strconv.ParseInt(eventID, 10, 64)
	if err != nil || id <= 0 {
		return
	}
	if r.snapshot.SSEFirstID == 0 {
		r.snapshot.SSEFirstID = id
	}
	r.snapshot.SSELastID = id
	if id > r.snapshot.SSEMaxID {
		r.snapshot.SSEMaxID = id
	}
	r.snapshot.SSETailIDs = appendBounded(r.snapshot.SSETailIDs, id, 8)
	if !isLog {
		return
	}
	if r.snapshot.sseLogIDs == nil {
		r.snapshot.sseLogIDs = make(map[int64]struct{})
	}
	if _, exists := r.snapshot.sseLogIDs[id]; exists {
		return
	}
	if len(r.snapshot.sseLogIDs) >= maxRecordedSSELogIDs {
		r.snapshot.SSELogIDsOverflow = true
		return
	}
	r.snapshot.sseLogIDs[id] = struct{}{}
}

func sanitizeCDPLocation(rawURL string, line, col int) string {
	path := "unknown"
	if parsed, err := url.Parse(rawURL); err == nil && parsed.Path != "" {
		clean := strings.Map(func(r rune) rune {
			if r < 0x20 || r == 0x7f {
				return -1
			}
			return r
		}, parsed.Path)
		if clean != "" {
			if len(clean) > 120 {
				clean = clean[:120]
			}
			path = clean
		}
	}
	return fmt.Sprintf("%s:%d:%d", path, line, col)
}

func appendBounded[T any](items []T, value T, max int) []T {
	items = append(items, value)
	if len(items) > max {
		items = items[len(items)-max:]
	}
	return items
}

type logFollowingBrowserState struct {
	HasLogRoot       bool               `json:"hasLogRoot"`
	HasFollowButton  bool               `json:"hasFollowButton"`
	Historical       bool               `json:"historical"`
	Following        bool               `json:"following"`
	Hidden           bool               `json:"hidden"`
	Pending          bool               `json:"pending"`
	LastID           *string            `json:"lastID"`
	TransitionScroll *float64           `json:"transitionScroll"`
	EventSource      *int               `json:"eventSource"`
	OpenPanels       []bool             `json:"openPanels"`
	Rows             int                `json:"rows"`
	OldestRowID      *string            `json:"oldestRowID"`
	NewestRowID      *string            `json:"newestRowID"`
	VisibleEndBottom *float64           `json:"visibleEndBottom"`
	ViewportHeight   int                `json:"viewportHeight"`
	Y                float64            `json:"y"`
	Markers          map[string]*string `json:"markers"`
}

func parsePositiveRowID(value *string) int64 {
	if value == nil || *value == "" {
		return 0
	}
	id, err := strconv.ParseInt(*value, 10, 64)
	if err != nil || id <= 0 {
		return 0
	}
	return id
}

type logFollowingDiagnostics struct {
	APIStatus        string
	APIQueuePosition int64
	APILogComplete   bool
	APILogTruncated  int
	APIMarkers       map[string]int64
	BrowserAvailable bool
	Browser          logFollowingBrowserState
	CDP              logFollowingCDPSnapshot
	ScreenshotPath   string
}

func classifyLogFollowingFailure(
	d logFollowingDiagnostics, expectedMarker string, expectFollowing bool,
) string {
	marker := expectedMarker
	if marker == "" {
		for _, candidate := range logFollowingMarkers {
			if d.APIMarkers[candidate] == 0 ||
				parsePositiveRowID(d.Browser.Markers[candidate]) == 0 {
				marker = candidate
				break
			}
		}
	}
	if marker == "" {
		return "other_assertion"
	}
	apiID := d.APIMarkers[marker]
	if apiID == 0 {
		if d.APILogComplete && d.APILogTruncated == 0 {
			return "missing_in_api"
		}
		return "diagnostics_incomplete"
	}
	if !d.BrowserAvailable {
		return "browser_state_unavailable"
	}
	if parsePositiveRowID(d.Browser.Markers[marker]) == 0 {
		oldestID := parsePositiveRowID(d.Browser.OldestRowID)
		if oldestID > 0 && apiID < oldestID {
			return "trimmed_from_dom"
		}
		if d.CDP.hasSSELogID(apiID) {
			return "streamed_not_rendered"
		}
		if d.CDP.SSELogIDsOverflow {
			return "diagnostics_incomplete"
		}
		return "persisted_not_streamed"
	}
	if expectFollowing && (!d.Browser.Following || d.Browser.Pending ||
		(d.Browser.VisibleEndBottom != nil &&
			*d.Browser.VisibleEndBottom > float64(d.Browser.ViewportHeight)+2)) {
		return "rendered_not_followed"
	}
	return "other_assertion"
}

func (f logFollowingBrowserFixture) startLogWorkload(
	t *testing.T, deploymentID int64, previous string,
) string {
	t.Helper()
	if f.namespace == "" {
		return ""
	}
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	name := fmt.Sprintf("^/?durpdeploy-%d-[0-9]+-[0-9a-f]+$", deploymentID)
	for ctx.Err() == nil {
		ids := strings.Fields(stagingRuntimeCommand(t, ctx, f.runtime,
			"ps", "--quiet", "--filter=name="+name,
			"--filter=label=io.durpdeploy.attempt",
			"--filter=label=io.durpdeploy.namespace="+f.runtime+":"+f.namespace,
		))
		if len(ids) > 1 {
			t.Fatalf(
				"multiple workloads for log fixture %d: %v",
				deploymentID,
				ids,
			)
		}
		if len(ids) == 1 && ids[0] != previous {
			openLogFollowingGate(t, ids[0], "start")
			return ids[0]
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatalf("no new workload for log fixture %d", deploymentID)
	return ""
}

func openLogFollowingGate(t *testing.T, workload, phase string) {
	t.Helper()
	if workload != "" {
		stagingRuntime(
			t,
			"exec",
			"--detach",
			workload,
			"touch",
			"/tmp/log-following-"+phase,
		)
	}
}

func (f logFollowingBrowserFixture) logFailure(
	t *testing.T, kind, logPath, expectedMarker string, expectFollowing bool,
) {
	t.Helper()
	if !t.Failed() {
		return
	}
	f.collectFailureDiagnostics(
		t, kind, logPath, expectedMarker, expectFollowing,
	)
}

func (f logFollowingBrowserFixture) collectFailureDiagnostics(
	t *testing.T, kind, logPath, expectedMarker string, expectFollowing bool,
) (logFollowingDiagnostics, string) {
	t.Helper()
	// Start all reads at failure, before a slow probe can skew the evidence.
	var (
		reads sync.WaitGroup
		mu    sync.Mutex
		diag  = logFollowingDiagnostics{
			APIMarkers: make(map[string]int64, len(logFollowingMarkers)),
		}
	)
	if logPath != "" {
		client := &http.Client{
			Timeout: 5 * time.Second,
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return http.ErrUseLastResponse
			},
		}
		reads.Go(func() {
			var execution struct {
				Status        string `json:"status"`
				QueuePosition int64  `json:"queue_position"`
			}
			path := strings.TrimSuffix(logPath, "/logs")
			if f.readLogDiagnostic(t, client, path, &execution) {
				switch execution.Status {
				case "pending", "queued", "running", "pending_approval",
					"awaiting_artifact_approval", "publishing_artifact",
					"succeeded", "failed", "cancelled", "cleanup_unconfirmed":
				default:
					execution.Status = "unknown"
				}
				mu.Lock()
				diag.APIStatus = execution.Status
				diag.APIQueuePosition = execution.QueuePosition
				mu.Unlock()
				t.Logf("API execution status=%s queue_position=%d",
					execution.Status, execution.QueuePosition)
			}
		})
		reads.Go(func() {
			markers, complete, truncated := f.logPersistedMarkers(
				t, client, logPath,
			)
			mu.Lock()
			diag.APIMarkers = markers
			diag.APILogComplete = complete
			diag.APILogTruncated = truncated
			mu.Unlock()
		})
	}
	state, ok := f.logBrowserState(t)
	diag.Browser = state
	diag.BrowserAvailable = ok
	// Snapshot CDP immediately after reading DOM so screenshot capture does
	// not ingest newer SSE events into the failure attribution.
	diag.CDP = f.cdp.current()
	if encoded, err := json.Marshal(diag.CDP); err == nil {
		t.Logf("Browser CDP diagnostics: %s", encoded)
	}
	diag.ScreenshotPath = f.captureFailureScreenshot(t, kind)
	reads.Wait()
	classification := classifyLogFollowingFailure(
		diag, expectedMarker, expectFollowing,
	)
	t.Logf(
		"Log following failure classification=%s expected_marker=%s expect_following=%t",
		classification,
		expectedMarker,
		expectFollowing,
	)
	return diag, classification
}

func (f logFollowingBrowserFixture) captureFailureScreenshot(
	t *testing.T, kind string,
) string {
	t.Helper()
	if f.b == nil {
		return ""
	}
	directory := os.Getenv("DURPDEPLOY_PACKAGE_UI_EVIDENCE")
	if directory == "" {
		directory = t.TempDir()
	}
	name := fmt.Sprintf("step-logs-%s-failure", kind)
	if err := f.b.writeScreenshotWithTimeout(
		directory, name, 5*time.Second, map[string]any{"format": "png"},
	); err != nil {
		t.Log("Browser failure screenshot unavailable")
		return ""
	}
	path := filepath.Join(directory, name+".png")
	t.Logf("Browser failure screenshot: %s", path)
	return path
}

func (f logFollowingBrowserFixture) readLogDiagnostic(
	t *testing.T, client *http.Client, path string, target any,
) bool {
	t.Helper()
	// Cleanup runs after t.Context is canceled. Use the client timeout here.
	req, err := http.NewRequest(http.MethodGet, f.base+path, nil)
	if err != nil {
		t.Logf("API diagnostic %s: invalid request", path)
		return false
	}
	req.Header.Set("Authorization", "Bearer "+f.token)
	response, err := client.Do(req)
	if err != nil {
		t.Logf("API diagnostic %s: request failed (timeout=%t)",
			path, os.IsTimeout(err))
		return false
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		t.Logf("API diagnostic %s: HTTP %d", path, response.StatusCode)
		return false
	}
	const maxBytes = 2 << 20
	body, err := io.ReadAll(io.LimitReader(response.Body, maxBytes+1))
	if err != nil || len(body) > maxBytes {
		t.Logf(
			"API diagnostic %s: response unreadable or over byte limit",
			path,
		)
		return false
	}
	if err := json.Unmarshal(body, target); err != nil {
		t.Logf("API diagnostic %s: invalid response JSON", path)
		return false
	}
	return true
}

func (f logFollowingBrowserFixture) logPersistedMarkers(
	t *testing.T, client *http.Client, logPath string,
) (map[string]int64, bool, int) {
	t.Helper()
	markers := make(map[string]int64, len(logFollowingMarkers))
	for _, marker := range logFollowingMarkers {
		markers[marker] = 0
	}
	var before int64
	complete := false
	truncated := 0
	// Two pages cover the default fixture. Allow one more for smaller pages.
	for range 3 {
		var page repository.LogPage
		path := logPath + "/page"
		if before != 0 {
			path += fmt.Sprintf("?before=%d", before)
		}
		if !f.readLogDiagnostic(t, client, path, &page) {
			break
		}
		if page.Items == nil {
			t.Log("API log diagnostic: response missing items")
			break
		}
		t.Logf("API log page before=%d next_before=%d last_id=%d rows=%d",
			before, page.NextBefore, page.LastID, len(page.Items))
		truncated += recordLogFollowingMarkers(page.Items, markers)
		if page.NextBefore == 0 {
			complete = true
			break
		}
		before = page.NextBefore
	}
	t.Logf(
		"API persisted marker row IDs (0=unseen, complete=%t, truncated=%d) %v",
		complete,
		truncated,
		markers,
	)
	return markers, complete, truncated
}

func recordLogFollowingMarkers(
	rows []repository.LogPreview, markers map[string]int64,
) int {
	truncated := 0
	for _, row := range rows {
		if row.Truncated {
			truncated++
		}
		for _, marker := range logFollowingMarkers {
			if markers[marker] == 0 && strings.Contains(row.Line, marker) {
				markers[marker] = row.ID
			}
		}
	}
	return truncated
}

func (f logFollowingBrowserFixture) logBrowserState(
	t *testing.T,
) (logFollowingBrowserState, bool) {
	t.Helper()
	if f.b == nil {
		t.Log("Browser follow state unavailable")
		return logFollowingBrowserState{}, false
	}
	var result struct {
		Result struct {
			Value json.RawMessage `json:"value"`
		} `json:"result"`
		Exception *struct{} `json:"exceptionDetails"`
	}
	expression := fmt.Sprintf(`(() => {
 const root = document.querySelector('[x-bind="logFollowing"]');
 const state = root && window.Alpine?.$data(root);
 const surface = root ?? document;
 const rows = [...surface.querySelectorAll('[data-log-id]')];
 const rowID = value => /^\d{1,19}$/.test(value) ? String(value) : null;
 const markers = %q.split(',');
 const visibleEnd = rows.findLast(row => row.checkVisibility());
 return {
  hasLogRoot: !!root, hasFollowButton: !!surface.querySelector('[data-follow-logs]'),
  historical: new URLSearchParams(location.search).has('before'),
  following: !!state?.followingLogs, hidden: document.hidden,
  pending: !!state?.logUpdate, lastID: rowID(state?.lastID),
  transitionScroll: window.transitionScroll,
  eventSource: state?.source?.readyState ?? null,
  openPanels: [...surface.querySelectorAll('details[data-step-index]')]
    .slice(0, 2).map(panel => panel.open),
  rows: rows.length, oldestRowID: rowID(rows[0]?.dataset.logId),
  newestRowID: rowID(rows.at(-1)?.dataset.logId),
  visibleEndBottom: visibleEnd?.getBoundingClientRect().bottom ?? null,
  viewportHeight: innerHeight, y: scrollY,
  markers: Object.fromEntries(markers.map(marker => [marker,
    rowID(rows.find(row => row.textContent.includes(marker))?.dataset.logId)]))
 };
})()`, strings.Join(logFollowingMarkers[:], ","))
	if err := f.b.wire.callWithTimeout(
		"Runtime.evaluate", f.b.session, 5*time.Second, map[string]any{
			"expression": expression, "returnByValue": true, "timeout": 5000,
		}, &result,
	); err != nil || result.Exception != nil ||
		len(result.Result.Value) == 0 {
		t.Log("Browser follow state unavailable")
		return logFollowingBrowserState{}, false
	}
	t.Logf("Browser follow state: %s", result.Result.Value)
	var state logFollowingBrowserState
	if err := json.Unmarshal(result.Result.Value, &state); err != nil {
		return logFollowingBrowserState{}, false
	}
	return state, true
}

func dispatchFollowEnterKey(t *testing.T, b *packageBrowser) {
	t.Helper()
	for _, event := range []string{"keyDown", "keyUp"} {
		text := ""
		if event == "keyDown" {
			text = "\r"
		}
		b.call(t, "Input.dispatchKeyEvent", map[string]any{
			"type": event, "key": "Enter", "code": "Enter",
			"windowsVirtualKeyCode": 13, "text": text,
		}, &struct{}{})
	}
}

func assertFollowOlderLogs(t *testing.T, b *packageBrowser, kind string) {
	t.Helper()
	if kind == "deployment" {
		b.evaluate(
			t,
			`document.querySelector('[data-step-index="0"]').open = true; true`,
		)
		b.wait(
			t,
			`Boolean(document.querySelector('details[data-step-index="0"] [data-step-older-logs]')?.offsetParent)`,
		)
		b.evaluate(
			t,
			`window.prevStep0Count = document.querySelectorAll('details[data-step-index="0"] [data-log-id]').length;
document.querySelector('details[data-step-index="0"] [data-step-older-logs]').click(); true`,
		)
		b.wait(
			t,
			`document.querySelectorAll('details[data-step-index="0"] [data-log-id]').length > window.prevStep0Count && location.search === ''`,
		)
		return
	}
	b.evaluate(
		t,
		`document.querySelector('[data-older-logs]').click(); true`,
	)
	b.wait(
		t,
		`location.search.includes('before=') && document.body.textContent.includes('Live updates are paused') && !document.querySelector('[data-follow-logs]')`,
	)
}

func openLazyDeploymentPanels(t *testing.T, b *packageBrowser) {
	t.Helper()
	b.waitFor(
		t,
		`document.querySelector('[data-follow-logs]')`,
		time.Minute,
	)
	b.wait(
		t,
		`document.querySelectorAll('details[data-step-index="0"][open], details[data-step-index="1"][open]').length === 0`,
	)
	b.evaluate(
		t,
		`document.querySelectorAll('details[data-step-index]').forEach(panel => panel.open = true); true`,
	)
}

func (f logFollowingBrowserFixture) check(t *testing.T, kind string) {
	t.Helper()
	b, base, api := f.b, f.base, f.api
	projectPath := fmt.Sprintf("/api/v1/projects/%d", f.projectID)
	var webPath, logPath string
	var deploymentID int64
	expectedMarker := "initial-2049"
	expectFollowing := true
	f.cdp.reset()
	t.Cleanup(func() {
		f.logFailure(t, kind, logPath, expectedMarker, expectFollowing)
	})
	body := map[string]int64{"environment_id": f.environmentID}
	if kind == "deployment" {
		body["release_id"] = f.releaseID
		var deployment db.Deployment
		api(t, "POST", projectPath+"/deployments", body, 201, &deployment)
		deploymentID = deployment.ID
		webPath = fmt.Sprintf("/deployments/%d", deployment.ID)
		logPath = "/api/v1" + webPath + "/logs"
	} else {
		var execution db.RunbookExecution
		api(t, "POST", fmt.Sprintf("%s/runbooks/%d/executions",
			projectPath, f.runbookID), body, 201, &execution)
		deploymentID = execution.DeploymentID
		webPath = fmt.Sprintf("/projects/%d/runbooks/executions/%d",
			f.projectID, execution.ID)
		logPath = fmt.Sprintf("%s/runbook-executions/%d/logs",
			projectPath, execution.ID)
	}
	t.Logf("%s log example: %s%s", kind, base, webPath)
	t.Logf("Log fixture deployment_id=%d", deploymentID)
	first := f.startLogWorkload(t, deploymentID, "")
	width := 1280
	if kind == "runbook" {
		width = 375
	}
	b.call(t, "Emulation.setDeviceMetricsOverride", map[string]any{
		"width": width, "height": 900, "deviceScaleFactor": 1,
		"mobile": false,
	}, &struct{}{})
	b.navigateBackTest(t, base+webPath)
	if kind == "deployment" {
		openLazyDeploymentPanels(t, b)
	}
	b.waitFor(
		t,
		fmt.Sprintf(
			`document.querySelector('[data-follow-logs]') && document.querySelectorAll('[data-log-id]').length === %d && document.querySelector('[x-bind="logFollowing"]').textContent.includes('initial-2049')`,
			repository.LogPageLimit,
		),
		time.Minute,
	)
	b.evaluate(
		t,
		`window.followRoot = document.querySelector('[x-bind="logFollowing"]');
window.followState = Alpine.$data(followRoot);
window.lastLog = () => [...followRoot.querySelectorAll('[data-log-id]')].filter(row => row.checkVisibility()).at(-1);
lastLog().scrollIntoView({block:'end',behavior:'instant'}); true`,
	)
	b.wait(t, `followState.followingLogs`)
	expectedMarker = "first-live-9"
	b.evaluate(t, `window.previousLast = followState.lastID; true`)
	openLogFollowingGate(t, first, "follow")
	b.wait(
		t,
		`BigInt(followState.lastID) > BigInt(previousLast) + 5n && followRoot.textContent.includes('first-live-9') && followState.logUpdate === null && lastLog().getBoundingClientRect().bottom <= innerHeight + 2`,
	)

	// Scroll away and keep the same surviving row in place during trimming.
	expectFollowing = false
	b.evaluate(
		t,
		`window.followAnchor = [...followRoot.querySelectorAll('[data-log-id]')].at(-100);
followAnchor.scrollIntoView({block:'start',behavior:'instant'}); true`,
	)
	b.wait(
		t,
		`!followState.followingLogs && followState.logUpdate === null && (
window.anchorTop = followAnchor.getBoundingClientRect().top,
window.previousOldest = followRoot.querySelector('[data-log-id]').dataset.logId,
true)`,
	)
	expectedMarker = "first-live-24"
	openLogFollowingGate(t, first, "trim")
	b.wait(
		t,
		`BigInt(followRoot.querySelector('[data-log-id]').dataset.logId) > BigInt(previousOldest) + 8n && followRoot.textContent.includes('first-live-24') && followState.logUpdate === null`,
	)
	b.wait(
		t,
		`followState.logUpdate === null && followAnchor.isConnected && Math.abs(followAnchor.getBoundingClientRect().top - anchorTop) < 2 && !followState.followingLogs`,
	)

	// Keyboard activation resumes following without changing panel choices.
	expectFollowing = true
	b.evaluate(
		t,
		`document.querySelector('[data-follow-logs]').focus(); true`,
	)
	dispatchFollowEnterKey(t, b)
	b.wait(
		t,
		`followState.followingLogs && lastLog().getBoundingClientRect().bottom <= innerHeight + 2`,
	)

	// Exercise the visibility boundary while real SSE output continues.
	expectFollowing = false
	b.evaluate(t, `window.hiddenScrolls = 0;
window.savedIntoView = Element.prototype.scrollIntoView;
window.savedScrollBy = window.scrollBy;
Element.prototype.scrollIntoView = function(...args) { hiddenScrolls++; return savedIntoView.apply(this,args); };
window.scrollBy = function(...args) { hiddenScrolls++; return savedScrollBy.apply(this,args); };
Object.defineProperty(document, 'hidden', {configurable:true,value:true});
document.dispatchEvent(new Event('visibilitychange'));
window.hiddenLast = followState.lastID; true`)
	expectedMarker = "first-live-39"
	openLogFollowingGate(t, first, "hidden")
	b.wait(t, `BigInt(followState.lastID) > BigInt(hiddenLast) + 5n`)
	b.wait(
		t,
		`!followState.followingLogs && hiddenScrolls === 0 && followRoot.textContent.includes('first-live-39') && followState.logUpdate === null`,
	)
	b.evaluate(
		t,
		`Element.prototype.scrollIntoView = savedIntoView; window.scrollBy = savedScrollBy;
delete document.hidden; document.dispatchEvent(new Event('visibilitychange'));
lastLog().scrollIntoView({block:'end',behavior:'instant'}); true`,
	)
	expectFollowing = true
	b.wait(t, `followState.followingLogs`)

	// Both panels stay open as the next step receives output.
	if kind == "runbook" {
		// Deliver a scroll event after the tail grows and before the follow frame.
		b.evaluate(t, `window.transitionScroll = null;
const observer = new MutationObserver(() => {
 const tail = lastLog();
 if (!followState.logUpdate || !tail?.textContent.includes('second-live-0')) return;
 observer.disconnect();
 window.scrollBy({top: 4, behavior: 'instant'});
 window.transitionScroll = tail.getBoundingClientRect().bottom;
 window.dispatchEvent(new Event('scroll'));
});
observer.observe(followRoot, {childList: true, subtree: true}); true`)
	}
	openLogFollowingGate(t, first, "transition")
	expectedMarker = "second-live-"
	second := f.startLogWorkload(t, deploymentID, first)
	b.waitFor(t, `lastLog()?.textContent.includes('second-live-')`, time.Minute)
	if kind == "runbook" {
		b.wait(
			t,
			`transitionScroll > innerHeight + 48 && followState.followingLogs`,
		)
	}
	b.wait(
		t,
		`lastLog().getBoundingClientRect().bottom <= innerHeight + 2`,
	)
	if kind == "deployment" {
		b.wait(
			t,
			`document.querySelectorAll('details[data-step-index="0"][open], details[data-step-index="1"][open]').length === 2`,
		)
		// New output in a closed panel must not become the visible endpoint.
		b.evaluate(
			t,
			`document.querySelector('[data-step-index="1"]').open = false;
window.visibleEndpoint = [...document.querySelectorAll('[data-step-index="0"] [data-log-id]')].at(-1);
document.querySelector('[data-follow-logs]').click();
window.closedLast = followState.lastID; true`,
		)
		b.wait(
			t,
			`followState.followingLogs && visibleEndpoint.getBoundingClientRect().bottom > 0 && visibleEndpoint.getBoundingClientRect().bottom <= innerHeight + 2 && !document.querySelector('[data-step-index="1"]').open`,
		)
	}
	openLogFollowingGate(t, second, "closed")
	if kind == "deployment" {
		b.wait(
			t,
			`BigInt(followState.lastID) > BigInt(closedLast) + 4n && visibleEndpoint.getBoundingClientRect().bottom <= innerHeight + 2 && !document.querySelector('[data-step-index="1"]').open`,
		)
		b.evaluate(
			t,
			`document.querySelector('[data-step-index="0"]').open = false;
document.querySelector('[data-step-index="1"]').open = true;
document.querySelector('[data-follow-logs]').click(); true`,
		)
	}
	// A wrapped latest row can span both viewport edges.
	expectedMarker = "wrapped-tail-end"
	openLogFollowingGate(t, second, "wrapped")
	b.waitFor(
		t,
		`followState.logUpdate === null && followState.followingLogs &&
lastLog()?.textContent.includes('wrapped-tail-end') &&
lastLog().getBoundingClientRect().bottom <= innerHeight + 2`,
		time.Minute,
	)
	b.evaluate(
		t,
		`window.tallRow = [...followRoot.querySelectorAll('[data-log-id]')].find(row => row.textContent.includes('wrapped-tail-end'));
tallRow.scrollIntoView({block:'start',behavior:'instant'}); window.scrollBy(0,200); true`,
	)
	expectFollowing = false
	b.wait(
		t,
		`!followState.followingLogs && tallRow.getBoundingClientRect().height > innerHeight && tallRow.getBoundingClientRect().top < 0 && tallRow.getBoundingClientRect().bottom > innerHeight`,
	)
	expectFollowing = true
	b.evaluate(
		t,
		`document.querySelector('[data-follow-logs]').click(); true`,
	)
	b.wait(
		t,
		`followState.followingLogs && tallRow.getBoundingClientRect().bottom > 0 && tallRow.getBoundingClientRect().bottom <= innerHeight + 2`,
	)
	expectedMarker = "final-follow-marker"
	openLogFollowingGate(t, second, "finish")
	b.waitFor(
		t,
		`followState.source === null && followRoot.textContent.includes('final-follow-marker')`,
		time.Minute,
	)
	b.wait(
		t,
		`lastLog().getBoundingClientRect().bottom <= innerHeight + 2`,
	)
	if kind == "deployment" {
		b.wait(
			t,
			`!document.querySelector('[data-step-index="0"]').open`,
		)
	}
	var logs []db.DeploymentLog
	api(t, "GET", logPath, nil, 200, &logs)
	found := false
	for _, log := range logs {
		found = found || log.Line == "final-follow-marker"
	}
	if !found {
		t.Fatal("public log API lost final output")
	}
	b.logPreviewScreenshot(t, kind+"-following-complete")
	assertFollowOlderLogs(t, b, kind)
}
