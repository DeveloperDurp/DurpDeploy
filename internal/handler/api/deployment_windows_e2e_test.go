//go:build e2e

package api_test

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"durpdeploy/internal/events"
	"durpdeploy/internal/window"
	"github.com/stretchr/testify/require"
)

func windowPaths(f *artifactE2E) (string, string) {
	suffix := fmt.Sprintf(
		"/environments/%d/deployment-windows",
		f.environment.ID,
	)
	return "/api/v1" + suffix, f.base() + suffix
}

func closedWindow() window.Policy {
	day := time.Now().AddDate(0, 0, 2).Weekday()
	return window.Policy{Mode: "custom", Windows: []window.Window{
		{Days: []int{int(day)}, Start: "09:00", End: "17:00"},
	}}
}

func checkWindowPolicy(
	t *testing.T, f *artifactE2E, path string, want window.Policy,
) {
	t.Helper()
	var got window.Policy
	decodeLifecycleTest(t, f.api(t, "GET", path, nil, 200), &got)
	require.Equal(t, want.Mode, got.Mode)
	require.ElementsMatch(t, want.Windows, got.Windows)
}

func checkWindowHold(t *testing.T, f *artifactE2E, id int64) string {
	t.Helper()
	path := fmt.Sprintf("/api/v1/deployments/%d", id)
	for _, endpoint := range []string{path, path + "/status"} {
		var got struct {
			Status string `json:"status"`
			Opens  int64  `json:"window_opens_at"`
		}
		decodeLifecycleTest(t, f.api(t, "GET", endpoint, nil, 200), &got)
		require.Equal(t, "queued", got.Status)
		require.Greater(t, got.Opens, time.Now().Unix())
	}
	return path
}

func TestDeploymentWindowsAPIE2E(t *testing.T) {
	f := newVerificationE2E(t)
	go f.h.runner.ServeQueue(t.Context())
	env, project := windowPaths(f)
	closed := closedWindow()
	open := window.Policy{Mode: "unrestricted"}
	inherit := window.Policy{Mode: "inherit"}
	release := verificationRelease(t, f, "1.0.0")
	admin := f.token
	author, maintainer, _ := createUserTokenSession(t, f, "author@example.test",
		"maintainer", f.project.ID, "maintainer")
	_, deployer, _ := createUserTokenSession(t, f, "deploy@example.test",
		"maintainer", f.project.ID, "deployer")
	_, viewer, _ := createUserTokenSession(t, f, "reader@example.test",
		"viewer", f.project.ID, "maintainer")
	ceiling := mintProjectToken(t, f, "deployer", f.project.ID)

	checkWindowPolicy(t, f, env, open)
	f.api(t, "PUT", env, inherit, 422)
	invalid := closedWindow()
	invalid.Windows[0].End = "24:00"
	f.api(t, "PUT", env, invalid, 422)
	invalid.Windows = make([]window.Window, window.MaxWindows+1)
	for i := range invalid.Windows {
		invalid.Windows[i] = closed.Windows[0]
	}
	f.api(t, "PUT", env, invalid, 422)
	f.api(t, "PUT", env, closed, 200)
	checkWindowPolicy(t, f, env, closed)
	checkWindowPolicy(t, f, project, inherit)
	held := verificationDeploy(t, f, release)
	path := checkWindowHold(t, f, held.ID)
	// A permission toast returns 200 but must not audit a successful change.
	web := permissionFixture{h: f.h, server: f.server}
	creds := permissionCredentials{
		session: memberRoleSession(t, f.h, author.ID),
	}
	web.request(t, "POST", strings.TrimPrefix(env, "/api/v1"),
		"mode=unrestricted", creds, true, 200)
	web.request(t, "POST", strings.TrimPrefix(path, "/api/v1")+"/run-now",
		"", creds, true, 200)
	// A held deployment must leave the shared slot free for runbooks.
	book := queueRunbookExecution(t, f, queueRunbook(t, f))
	f.completion(t, book.DeploymentID, events.RunbookSucceeded)
	checkWindowHold(t, f, held.ID)

	for _, token := range []string{viewer, deployer, ceiling.ID} {
		f.token = token
		checkWindowPolicy(t, f, project, inherit)
		f.api(t, "PUT", project, open, 403)
		f.api(t, "DELETE", project, nil, 403)
		f.api(t, "POST", path+"/run-now", nil, 403)
	}
	f.token = viewer
	f.api(t, "POST", path+"/cancel", nil, 403)
	f.token = deployer
	f.api(t, "POST", path+"/cancel", nil, 200)
	waitVerificationStatus(t, f, held.ID, "cancelled")
	f.token = admin
	f.api(t, "POST", path+"/run-now", nil, 409)

	f.token = maintainer
	f.api(t, "PUT", env, open, 403)
	f.api(t, "DELETE", env, nil, 403)
	f.api(t, "PUT", project, window.Policy{Mode: "custom"}, 422)
	f.api(t, "PUT", project, closed, 200)
	checkWindowPolicy(t, f, project, closed)
	held = verificationDeploy(t, f, release)
	path = checkWindowHold(t, f, held.ID)
	f.api(t, "POST", path+"/run-now", nil, 403)
	// An explicit opt-out releases existing work despite the closed default.
	f.api(t, "PUT", project, open, 200)
	checkWindowPolicy(t, f, project, open)
	f.completion(t, held.ID, events.DeploymentSucceeded)

	f.api(t, "DELETE", project, nil, 204)
	checkWindowPolicy(t, f, project, inherit)
	f.token = admin
	held = verificationDeploy(t, f, release)
	path = checkWindowHold(t, f, held.ID)
	f.api(t, "POST", path+"/run-now", nil, 204)
	f.completion(t, held.ID, events.DeploymentSucceeded)
	f.api(t, "POST", path+"/run-now", nil, 409)
	f.api(t, "DELETE", env, nil, 204)
	checkWindowPolicy(t, f, env, open)
	for action, want := range map[string]int{
		"set_environment_windows": 1, "delete_environment_windows": 1,
		"set_project_windows": 2, "delete_project_windows": 1,
		"deployment_window_run_now": 1,
	} {
		var count int
		err := f.h.repo.DB.QueryRowContext(t.Context(),
			"SELECT COUNT(*) FROM audit_log WHERE action = ?", action,
		).Scan(&count)
		require.NoError(t, err)
		require.Equal(t, want, count, action)
	}
}

func TestDeploymentWindowsApprovalAPIE2E(t *testing.T) {
	f := newVerificationE2E(t)
	go f.h.runner.ServeQueue(t.Context())
	env, _ := windowPaths(f)
	f.api(t, "PUT", env, closedWindow(), 200)
	requireArgoPackageApproval(t, f)
	// A scoped token cannot inspect or configure an unrelated environment.
	scoped := *f
	scoped.token = mintProjectToken(t, f, "maintainer", f.project.ID).ID
	scoped.environment = seedEnv(t, f.h.repo)
	otherEnv, otherProject := windowPaths(&scoped)
	scoped.api(t, "GET", otherEnv, nil, 404)
	scoped.api(t, "GET", otherProject, nil, 404)
	scoped.api(t, "PUT", otherProject, closedWindow(), 404)

	release := verificationRelease(t, f, "approval")
	dep := verificationDeploy(t, f, release)
	require.Equal(t, "pending_approval", dep.Status)
	path := fmt.Sprintf("/api/v1/deployments/%d", dep.ID)
	f.api(t, "POST", path+"/run-now", nil, 409)
	f.api(t, "DELETE", env, nil, 204)
	require.NoError(t, f.h.repo.ReconcileDeploymentQueues(t.Context()))
	waitVerificationStatus(t, f, dep.ID, "pending_approval")
	f.api(t, "PUT", env, closedWindow(), 200)
	f.api(t, "POST", path+"/approve", nil, 200)
	checkWindowHold(t, f, dep.ID)
	f.api(t, "DELETE", env, nil, 204)
	f.completion(t, dep.ID, events.DeploymentSucceeded)
}

func TestDeploymentWindowsScheduledAPIE2E(t *testing.T) {
	f := newScheduleTransitionFixture(t, "fire")
	env, _ := windowPaths(f.artifactE2E)
	f.api(t, "PUT", env, closedWindow(), 200)
	// A held occurrence must not stop the next scheduled request.
	f.sched.Tick(t.Context())
	f.now = f.now.Add(time.Minute)
	f.sched.Tick(t.Context())
	f.editSchedule(t, "disabled")
	var page struct{ Items []struct{ ID int64 } }
	decodeLifecycleTest(
		t,
		f.api(t, "GET", f.base()+"/deployments", nil, 200),
		&page,
	)
	require.Len(t, page.Items, 2)
	for _, dep := range page.Items {
		checkWindowHold(t, f.artifactE2E, dep.ID)
	}
}
