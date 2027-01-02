package handler

import (
	"errors"
	"net/http"
	"strconv"
)

// LogPageCursor parses the exclusive upper row ID used by web and API pages.
func LogPageCursor(r *http.Request) (int64, error) {
	raw := r.URL.Query().Get("before")
	if raw == "" {
		return 0, nil
	}
	before, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || before <= 0 {
		return 0, errors.New("before must be a positive log ID")
	}
	return before, nil
}

// LogPageStepIndex parses the optional step_index filter for log pages.
// Omitted returns nil (all rows). -1 selects unscoped deployment messages.
func LogPageStepIndex(r *http.Request) (*int64, error) {
	raw := r.URL.Query().Get("step_index")
	if raw == "" {
		return nil, nil
	}
	index, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || index < -1 {
		return nil, errors.New(
			"step_index must be -1 or a non-negative integer",
		)
	}
	return &index, nil
}
