package handler

import (
	"testing"
	"time"

	"durpdeploy/internal/repository"
)

// useZone swaps the process location for the test and restores it.
func useZone(t *testing.T, zone string) {
	t.Helper()
	loc, err := time.LoadLocation(zone)
	if err != nil {
		t.Fatalf("load %s: %v", zone, err)
	}
	original := time.Local
	time.Local = loc
	t.Cleanup(func() { time.Local = original })
}

func TestMatchCredentialKindAndID(t *testing.T) {
	rows := []repository.Credential{
		{Kind: "variable", ID: 1, ExpiresAt: 1000},
		{Kind: "package", ID: 1, ExpiresAt: 2000},
		{Kind: "variable", ID: 2, Inherited: true, ExpiresAt: 3000},
	}
	row, ok := matchCredential(rows, "variable", 1)
	if !ok || row.ExpiresAt != 1000 {
		t.Fatalf("variable match: %v, %v", row, ok)
	}
	row, ok = matchCredential(rows, "package", 1)
	if !ok || row.ExpiresAt != 2000 {
		t.Fatalf("package match: %v, %v", row, ok)
	}
	if _, ok := matchCredential(rows, "variable", 2); ok {
		t.Fatal("inherited row must not match")
	}
	if _, ok := matchCredential(rows, "lifecycle", 1); ok {
		t.Fatal("unknown kind must not match")
	}
}

func TestCredentialFormTimeDST(t *testing.T) {
	useZone(t, "America/New_York")

	// 2026-11-01 repeats 01:00-01:59:59. Both occurrences render the same
	// wall clock, so an unchanged value must keep its stored instant.
	firstOccurrence := time.Date(2026, 11, 1, 1, 30, 0, 0, time.Local).Unix()
	secondOccurrence := firstOccurrence + 3600
	if time.Unix(firstOccurrence, 0).Format("2006-01-02T15:04") !=
		time.Unix(secondOccurrence, 0).Format("2006-01-02T15:04") {
		t.Fatal("test setup: expected a repeated wall clock")
	}
	got, err := credentialFormTime(
		time.Unix(secondOccurrence, 0).Format("2006-01-02T15:04"),
		secondOccurrence,
	)
	if err != nil || got != secondOccurrence {
		t.Fatalf("unchanged ambiguous value: %d, %v", got, err)
	}
	// A newly entered ambiguous value resolves to the first occurrence.
	got, err = credentialFormTime("2026-11-01T01:30", 0)
	if err != nil || got != firstOccurrence {
		t.Fatalf("new ambiguous value: %d, %v", got, err)
	}

	// 2026-03-08 skips 02:00-02:59:59; the wall clock is unreachable.
	if _, err := credentialFormTime("2026-03-08T02:30", 0); err == nil {
		t.Fatal("skipped wall clock must be rejected")
	}
	// Ordinary values still parse in the server zone.
	got, err = credentialFormTime("2026-06-01T12:00", 0)
	want := time.Date(2026, 6, 1, 12, 0, 0, 0, time.Local).Unix()
	if err != nil || got != want {
		t.Fatalf("ordinary value: %d, %v", got, err)
	}
}

func TestParseDateBoundsDST(t *testing.T) {
	cases := []struct {
		zone string
		day  string
	}{
		// Spring forward: 23-hour day with an intact midnight.
		{"America/New_York", "2026-03-08"},
		// Spring forward at midnight: 00:00 is skipped.
		{"America/Santiago", "2026-09-06"},
		{"Africa/Cairo", "2026-04-24"},
		// Fall back at midnight: the previous day repeats its final hour.
		{"America/Santiago", "2026-04-04"},
		{"Africa/Cairo", "2026-10-29"},
		// The days after those fall-backs.
		{"America/Santiago", "2026-04-05"},
		{"Africa/Cairo", "2026-10-30"},
		// A plain 24-hour day.
		{"America/New_York", "2026-06-15"},
	}
	for _, tc := range cases {
		t.Run(tc.zone+" "+tc.day, func(t *testing.T) {
			useZone(t, tc.zone)
			start, ok := parseDateStart(tc.day)
			if !ok {
				t.Fatalf("parseDateStart(%q) failed", tc.day)
			}
			end, ok := parseDateEnd(tc.day)
			if !ok {
				t.Fatalf("parseDateEnd(%q) failed", tc.day)
			}
			if end <= start {
				t.Fatalf("end %d not after start %d", end, start)
			}
			// The bounds render the typed calendar date, and the
			// seconds outside them do not.
			for _, probe := range []int64{start, end} {
				if got := time.Unix(probe, 0).Format(dateOnlyLayout); got != tc.day {
					t.Fatalf("bound %d renders %s, want %s", probe, got, tc.day)
				}
			}
			if got := time.Unix(start-1, 0).Format(dateOnlyLayout); got == tc.day {
				t.Fatalf(
					"start %d is not the first instant of %s",
					start,
					tc.day,
				)
			}
			if got := time.Unix(end+1, 0).Format(dateOnlyLayout); got == tc.day {
				t.Fatalf("end %d is not the last instant of %s", end, tc.day)
			}
		})
	}
}

func TestParseDateBoundsSkippedDay(t *testing.T) {
	useZone(t, "Pacific/Apia")
	// Samoa skipped 2011-12-30 entirely when it jumped the date line.
	skip := time.Date(2011, 12, 30, 0, 0, 0, 0, time.Local)
	if y, m, d := skip.In(time.Local).Date(); y == 2011 &&
		m == time.December && d == 30 {
		t.Skip("zone data no longer skips 2011-12-30")
	}
	// A request for the skipped day must be rejected, not loop forever.
	if _, ok := parseDateStart("2011-12-30"); ok {
		t.Fatal("nonexistent calendar day must be rejected")
	}
	if _, ok := parseDateEnd("2011-12-30"); ok {
		t.Fatal("nonexistent calendar day end must be rejected")
	}
	// The preceding day ends where the next existing day begins.
	start, ok := parseDateStart("2011-12-29")
	if !ok {
		t.Fatal("parseDateStart(2011-12-29) failed")
	}
	end, ok := parseDateEnd("2011-12-29")
	if !ok {
		t.Fatal("parseDateEnd(2011-12-29) failed")
	}
	wantEnd := time.Date(2011, 12, 31, 0, 0, 0, 0, time.Local).
		Add(-time.Second).Unix()
	if end != wantEnd {
		t.Fatalf("end = %d, want %d", end, wantEnd)
	}
	for _, probe := range []int64{start, end} {
		if got := time.Unix(probe, 0).Format(dateOnlyLayout); got != "2011-12-29" {
			t.Fatalf("bound %d renders %s, want 2011-12-29", probe, got)
		}
	}
}
