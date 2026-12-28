package window

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestWindowDays(t *testing.T) {
	var w Window
	require.Error(t, json.Unmarshal([]byte(`{"days":[null]}`), &w))
	require.NoError(t, json.Unmarshal([]byte(`{"days":[0,6]}`), &w))
	require.Equal(t, Days{0, 6}, w.Days)
}

func TestValidate(t *testing.T) {
	require.NoError(t, Policy{Mode: Inherit}.Validate(true))
	require.Error(t, Policy{Mode: Inherit}.Validate(false))
	require.NoError(t, Policy{Mode: Unrestricted}.Validate(false))
	require.True(t, Policy{Mode: Unrestricted}.NextOpen(time.Now()).IsZero())
	valid := Window{[]int{0, 6}, "00:00", "23:59"}
	require.NoError(t, Policy{Custom, []Window{valid}}.Validate(false))
	require.Error(t, Policy{Unrestricted, []Window{valid}}.Validate(true))
	require.Error(t, Policy{Inherit, []Window{valid}}.Validate(true))
	require.Error(t, Policy{}.Validate(true))
	require.Error(t, Policy{Mode: Custom}.Validate(true))
	for _, w := range []Window{
		{nil, "12:00", "13:00"},
		{[]int{-1}, "12:00", "13:00"},
		{[]int{7}, "12:00", "13:00"},
		{[]int{0, 0}, "12:00", "13:00"},
		{[]int{1}, "9:00", "13:00"},
		{[]int{2}, "09:00", "24:00"},
		{[]int{3}, "09:60", "13:00"},
		{[]int{4}, "09:00", "09:00"},
		{[]int{5}, "10:00", "10:15:00"},
	} {
		require.Error(t, Policy{Custom, []Window{valid, w}}.Validate(true), w)
	}
}

func TestNextOpen(t *testing.T) {
	loc, err := time.LoadLocation("America/New_York")
	require.NoError(t, err)
	parse := func(s string) time.Time {
		at, err := time.Parse(time.RFC3339, s)
		require.NoError(t, err)
		return at.In(loc)
	}
	sun := []int{0}
	weekly := []Window{
		{[]int{5, 6}, "22:00", "02:00"},
		{sun, "03:00", "04:00"},
		{sun, "01:30", "03:00"},
	}
	for _, tc := range []struct {
		name    string
		windows []Window
		now     string
		want    string
	}{
		{"start inclusive", weekly, "2026-01-02T22:00:00-05:00", ""},
		{"overnight", weekly, "2026-01-03T01:59:59-05:00", ""},
		{
			"end exclusive", weekly,
			"2026-01-03T02:00:00-05:00", "2026-01-03T22:00:00-05:00",
		},
		{"week wrap", weekly, "2026-01-04T00:01:00-05:00", ""},
		{"overlap", weekly, "2026-01-04T01:30:00-05:00", ""},
		{"adjacent", weekly, "2026-01-04T03:00:00-05:00", ""},
		{
			"earliest", weekly[1:],
			"2026-01-04T04:00:59-05:00", "2026-01-11T01:30:00-05:00",
		},
		{
			"spring gap", []Window{{sun, "02:10", "02:40"}},
			"2026-03-08T01:59:59-05:00", "2026-03-15T02:10:00-04:00",
		},
		{
			"spring partial", []Window{{sun, "02:30", "03:01"}},
			"2026-03-08T01:10:00-05:00", "2026-03-08T03:00:00-04:00",
		},
		{
			"fall repeated", []Window{{sun, "01:10", "01:30"}},
			"2026-11-01T01:35:00-04:00", "2026-11-01T01:10:00-05:00",
		},
		{
			"fall second hour", []Window{{sun, "01:10", "01:30"}},
			"2026-11-01T01:10:00-05:00", "",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := Policy{Custom, tc.windows}
			require.NoError(t, p.Validate(false))
			var want time.Time
			if tc.want != "" {
				want = parse(tc.want)
			}
			require.Equal(t, want, p.NextOpen(parse(tc.now)))
		})
	}
}
