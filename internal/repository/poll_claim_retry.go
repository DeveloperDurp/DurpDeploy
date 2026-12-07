package repository

import (
	"context"

	"durpdeploy/internal/mssqldriver"
)

func withPollClaimRetry(ctx context.Context, operation func() error) error {
	_, err := withPollClaimRetryValue(ctx, func() (struct{}, error) {
		return struct{}{}, operation()
	})
	return err
}

// SQL Server rolls back a deadlock victim before returning error 1205. Retry
// the complete claim, including candidate selection and payload preparation.
func withPollClaimRetryValue[T any](
	ctx context.Context, operation func() (T, error),
) (T, error) {
	var result T
	err := mssqldriver.RetryDeadlock(ctx, func() error {
		var err error
		result, err = withSQLiteBusyRetryValue(ctx, operation)
		return err
	})
	return result, err
}
