package mssqldriver

import (
	"context"
	"errors"
	"time"

	mssql "github.com/microsoft/go-mssqldb"
)

// RetryDeadlock repeats a complete database operation after SQL Server rolls
// back a deadlock victim. The operation must open any transaction it needs.
func RetryDeadlock(ctx context.Context, operation func() error) error {
	for attempt := 0; ; attempt++ {
		if err := ctx.Err(); err != nil {
			return err
		}
		err := operation()
		if err == nil || attempt >= 2 {
			return err
		}
		var deadlock mssql.Error
		if !errors.As(err, &deadlock) || deadlock.Number != 1205 {
			return err
		}
		timer := time.NewTimer(time.Duration(attempt+1) * 50 * time.Millisecond)
		select {
		case <-ctx.Done():
			timer.Stop()
			return ctx.Err()
		case <-timer.C:
		}
	}
}
