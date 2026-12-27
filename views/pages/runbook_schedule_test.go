package pages

import (
	"net/http/httptest"
	"strings"
	"testing"

	"durpdeploy/internal/auth"
	"durpdeploy/internal/db"

	"github.com/stretchr/testify/require"
)

func TestRunbookSchedulePauseControls(t *testing.T) {
	for _, tc := range []struct {
		role               string
		configured, paused int64
		action             string
	}{
		{"viewer", 1, 0, ""},
		{"deployer", 1, 1, ""},
		{"maintainer", 1, 0, "pause"},
		{"maintainer", 1, 1, "resume"},
		{"admin", 0, 1, ""},
	} {
		request := auth.SetUser(
			httptest.NewRequest("GET", "/", nil), &db.User{Role: tc.role},
		)
		schedule := db.RunbookSchedule{
			ID: 3, GitName: "nightly", GitEnabled: tc.configured,
			GitPaused: tc.paused, Enabled: tc.configured * (1 - tc.paused),
		}
		var html strings.Builder
		err := RunbookScheduleAction(1, 2, schedule).Render(
			request.Context(), &html,
		)
		require.NoError(t, err)
		if tc.action == "" {
			require.NotContains(t, html.String(), "<form")
		} else {
			require.Contains(t, html.String(), "/schedules/3/"+tc.action)
		}
		if tc.paused != 0 {
			require.Contains(t, html.String(), "Paused locally")
		}
	}
}
