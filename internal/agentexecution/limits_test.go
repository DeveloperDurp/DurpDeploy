package agentexecution

import (
	"errors"
	"math"
	"testing"

	"durpdeploy/internal/config"
)

func TestConfiguredExecutionLimits(t *testing.T) {
	for _, limits := range []config.ExecutionLimits{
		{MaxRetries: 0, MaxTimeoutSeconds: 3, DefaultTimeoutSeconds: 3},
		{MaxRetries: 11, MaxTimeoutSeconds: 172800, DefaultTimeoutSeconds: 300},
	} {
		for _, tc := range []struct {
			timeout, retries int64
			valid            bool
		}{
			{0, 0, true}, {limits.MaxTimeoutSeconds, limits.MaxRetries, true},
			{-1, 0, false}, {0, -1, false},
			{limits.MaxTimeoutSeconds + 1, 0, false}, {0, limits.MaxRetries + 1, false},
			{math.MaxInt64, 0, false}, {0, math.MaxInt64, false},
		} {
			err := ValidateLimitsWithPolicy(tc.timeout, tc.retries, limits)
			if (err == nil) != tc.valid ||
				(!tc.valid && !errors.Is(err, ErrLimits)) {
				t.Fatalf(
					"policy=%+v timeout=%d retries=%d valid=%v: %v",
					limits,
					tc.timeout,
					tc.retries,
					tc.valid,
					err,
				)
			}
		}
	}
}
