package pages

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"durpdeploy/internal/auth"
	"durpdeploy/internal/db"
)

func TestProjectAccessOverviewEmptyColspan(t *testing.T) {
	cases := []struct {
		name      string
		role      string
		canManage bool
		wantSpan  string
	}{
		{"admin can manage", "admin", true, `colspan="4"`},
		{"admin read-only", "admin", false, `colspan="3"`},
		{"viewer cannot write", "viewer", true, `colspan="3"`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, "/", nil)
			req = auth.SetUser(req, &db.User{Role: tc.role})
			var buf bytes.Buffer
			err := ProjectAccessOverview(
				1, nil, nil, nil, tc.canManage, "",
			).Render(req.Context(), &buf)
			if err != nil {
				t.Fatalf("render: %v", err)
			}
			body := buf.String()
			want := `<td ` + tc.wantSpan +
				` class="text-center opacity-70 py-4">` +
				`No access groups assigned.</td>`
			if !strings.Contains(body, want) {
				t.Fatalf("missing %q in:\n%s", want, body)
			}
		})
	}
}
