package handler_test

import (
	"fmt"
	"net/http"
	"net/url"
	"testing"
	"time"

	"durpdeploy/views/pages"
)

// Regression test: re-saving a credential with the rendered, unchanged
// wall-clock date must keep the stored instant. A daylight-saving fall-back
// hour renders two distinct instants identically; the previous ID-keyed
// lookup could match another credential and silently shift the instant.
func TestCredentialWebSaveUnchangedRepeatsHour(t *testing.T) {
	loc, err := time.LoadLocation("America/New_York")
	if err != nil {
		t.Fatalf("load zone: %v", err)
	}
	original := time.Local
	time.Local = loc
	t.Cleanup(func() { time.Local = original })
	h := newProjectHarness(t)
	enableTestSecretBox(t, h)
	project := h.makeProject("credential-dst-save")

	status, body := submitWebForm(
		t,
		h,
		http.MethodPost,
		fmt.Sprintf("/projects/%d/credentials", project.ID),
		url.Values{
			"name":       {"DST_TOKEN"},
			"value":      {"private-value"},
			"expires_at": {"2026-11-01T01:30"},
		},
		false,
	)
	if status != http.StatusSeeOther {
		t.Fatalf("create credential = %d: %s", status, body)
	}

	vars, err := h.repo.ListVariablesByProject(t.Context(), project.ID)
	if err != nil || len(vars) != 1 {
		t.Fatalf("list variables = %v, %v", vars, err)
	}
	// Form parsing resolves the ambiguous wall clock to the first
	// occurrence. Seed the second occurrence so the regression below
	// cannot pass through ordinary re-parsing alone.
	first := vars[0].ExpiresAt
	second := first + 3600
	if zone, _ := time.Unix(first, 0).In(time.Local).Zone(); zone != "EDT" {
		t.Fatalf("expected the first occurrence (EDT), got %s", zone)
	}
	if _, err := h.repo.DB.ExecContext(
		t.Context(),
		"UPDATE variables SET expires_at = ? WHERE id = ?",
		second,
		vars[0].ID,
	); err != nil {
		t.Fatalf("seed second occurrence: %v", err)
	}
	if time.Unix(second, 0).In(time.Local).Format("2006-01-02T15:04") !=
		time.Unix(first, 0).In(time.Local).Format("2006-01-02T15:04") {
		t.Fatal("test setup: expected a repeated wall clock")
	}
	stored := second

	status, body = submitWebForm(
		t,
		h,
		http.MethodPost,
		fmt.Sprintf(
			"/projects/%d/credentials/variable/%d",
			project.ID,
			vars[0].ID,
		),
		url.Values{
			"revision":   {"0"},
			"expires_at": {pages.CredentialDate(stored)},
		},
		false,
	)
	if status != http.StatusSeeOther {
		t.Fatalf("save credential = %d: %s", status, body)
	}

	vars, err = h.repo.ListVariablesByProject(t.Context(), project.ID)
	if err != nil || len(vars) != 1 {
		t.Fatalf("re-list variables = %v, %v", vars, err)
	}
	if vars[0].ExpiresAt != stored {
		t.Fatalf(
			"unchanged save shifted the instant: got %d, want %d",
			vars[0].ExpiresAt,
			stored,
		)
	}
}
