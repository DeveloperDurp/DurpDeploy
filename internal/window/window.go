// Package window evaluates weekly deployment windows in server local time.
package window

import (
	"encoding/json"
	"errors"
	"time"
)

const (
	MaxWindows   = 128
	Inherit      = "inherit"
	Unrestricted = "unrestricted"
	Custom       = "custom"
)

type Policy struct {
	Mode    string   `json:"mode"`
	Windows []Window `json:"windows"`
}

type Window struct {
	Days  Days   `json:"days"`
	Start string `json:"start"`
	End   string `json:"end"`
}

// Days rejects null elements. Decoding them into []int would allow Sunday.
type Days []int

func (d *Days) UnmarshalJSON(data []byte) error {
	var values []*int
	if err := json.Unmarshal(data, &values); err != nil {
		return err
	}
	*d = make(Days, len(values))
	for i, value := range values {
		if value == nil {
			return errors.New("a day cannot be null")
		}
		(*d)[i] = *value
	}
	return nil
}

func (p Policy) Validate(project bool) error {
	switch p.Mode {
	case Inherit:
		if !project {
			return errors.New("only projects can inherit deployment windows")
		}
	case Unrestricted:
	case Custom:
		if len(p.Windows) == 0 {
			return errors.New("add at least one deployment window")
		}
		if len(p.Windows) > MaxWindows {
			return errors.New("use at most 128 deployment windows")
		}
		for _, w := range p.Windows {
			if err := w.validate(); err != nil {
				return err
			}
		}
		return nil
	default:
		return errors.New("invalid deployment window mode")
	}
	if len(p.Windows) != 0 {
		return errors.New("only custom policies can contain windows")
	}
	return nil
}

func (w Window) validate() error {
	if len(w.Days) == 0 {
		return errors.New("select at least one day per window")
	}
	var seen [7]bool
	for _, day := range w.Days {
		if day < 0 || day >= len(seen) || seen[day] {
			return errors.New(
				"select distinct days from Sunday (0) to Saturday (6)",
			)
		}
		seen[day] = true
	}
	if minute(w.Start) < 0 || minute(w.End) < 0 || w.Start == w.End {
		return errors.New("enter different start and end times in HH:MM format")
	}
	return nil
}

func minute(s string) int {
	t, err := time.Parse("15:04", s)
	if len(s) != 5 || err != nil {
		return -1
	}
	return t.Hour()*60 + t.Minute()
}

// NextOpen returns zero if the validated, effective policy allows a start.
// Otherwise it returns the first allowed instant in now's location.
func (p Policy) NextOpen(now time.Time) time.Time {
	if p.Mode != Custom {
		return time.Time{}
	}
	for at := now; ; {
		delay := p.minutesUntilOpen(at)
		if delay == 0 {
			if at.Equal(now) {
				return time.Time{}
			}
			return at
		}
		next := at.Truncate(time.Minute).Add(time.Duration(delay) * time.Minute)
		// Recalculate at every offset change. A transition may skip the
		// opening minute, jump into an open window, or repeat a window.
		_, change := at.ZoneBounds()
		if change.IsZero() || change.After(next) {
			return next
		}
		at = change
	}
}

func (p Policy) minutesUntilOpen(at time.Time) int {
	const day = 24 * 60
	const week = 7 * day
	current := int(at.Weekday())*day + at.Hour()*60 + at.Minute()
	delay := week
	for _, w := range p.Windows {
		start := minute(w.Start)
		duration := (minute(w.End) - start + day) % day
		for _, weekday := range w.Days {
			elapsed := (current - weekday*day - start + week) % week
			if elapsed < duration {
				return 0
			}
			delay = min(delay, week-elapsed)
		}
	}
	return delay
}
