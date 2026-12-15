package repository

import (
	"bytes"
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"durpdeploy/internal/db"
)

type sqliteCodeError int

func (err sqliteCodeError) Error() string { return "sqlite test error" }
func (err sqliteCodeError) Code() int     { return int(err) }

func TestSQLiteBusyClassificationRetriesSnapshotConflicts(t *testing.T) {
	tests := []struct {
		name string
		err  error
		busy bool
	}{
		{name: "primary busy", err: sqliteCodeError(5), busy: true},
		{name: "snapshot conflict", err: sqliteCodeError(517), busy: true},
		{name: "locked", err: sqliteCodeError(6), busy: false},
		{name: "extended busy", err: sqliteCodeError(5 | 1<<8), busy: false},
		{name: "arbitrary", err: errors.New("database is locked"), busy: false},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if got := IsSQLiteBusy(test.err); got != test.busy {
				t.Fatalf("IsSQLiteBusy()=%v want=%v", got, test.busy)
			}
		})
	}
}

func TestSQLiteBusyRetryValueReturnsOnlySuccessfulAttempt(t *testing.T) {
	// Given
	attempts := 0

	// When
	result, err := withSQLiteBusyRetryValue(
		t.Context(),
		func() (string, error) {
			attempts++
			if attempts <= 5 {
				return "stale rolled-back claim", sqliteCodeError(
					sqliteBusySnapshotCode,
				)
			}
			return "", nil
		},
	)

	// Then
	if err != nil {
		t.Fatal(err)
	}
	if attempts != 6 || result != "" {
		t.Fatalf(
			"attempts=%d result=%q, want successful empty result",
			attempts,
			result,
		)
	}
}

func TestClaimRemoteDeploymentRetriesSQLiteBusyAtomically(t *testing.T) {
	engine := newDeploymentCreationEngine(t, "SQLite")
	engine.dsn = strings.Replace(
		engine.dsn,
		"busy_timeout(5000)",
		"busy_timeout(0)",
		1,
	)
	claimer, locker := openDeploymentCreationEngine(t, engine)
	created := createLegacyRemoteDeployment(t, claimer)
	lock := holdClaimWriter(t, locker.DB)
	started := make(chan struct{})
	type claimResult struct {
		claim   RemoteClaim
		claimed bool
		err     error
	}
	result := make(chan claimResult, 1)
	prepareCalls := 0
	go func() {
		close(started)
		claim, claimed, claimErr := claimer.ClaimRemoteDeploymentPayload(
			context.Background(),
			"race-agent",
			func(RemotePayloadSnapshot) (RemotePreparedClaim, error) {
				prepareCalls++
				return RemotePreparedClaim{
					Token:      "one-token",
					TokenHash:  bytes.Repeat([]byte{1}, 32),
					Ciphertext: []byte("sealed"),
				}, nil
			},
		)
		result <- claimResult{claim: claim, claimed: claimed, err: claimErr}
	}()
	<-started
	timer := time.NewTimer(50 * time.Millisecond)
	defer timer.Stop()
	<-timer.C
	if err := lock.Rollback(); err != nil {
		t.Fatal(err)
	}

	got := <-result
	if got.err != nil || !got.claimed {
		t.Fatalf("claimed=%v error=%v", got.claimed, got.err)
	}
	if got.claim.DeploymentID != created.ID || prepareCalls != 1 {
		t.Fatalf(
			"deployment=%d prepare calls=%d",
			got.claim.DeploymentID,
			prepareCalls,
		)
	}
	var claimedRows int
	if err := claimer.DB.QueryRowContext(
		t.Context(),
		"SELECT COUNT(*) FROM remote_deployment_claims WHERE state='claimed'",
	).Scan(&claimedRows); err != nil {
		t.Fatal(err)
	}
	if claimedRows != 1 {
		t.Fatalf("claimed rows=%d want=1", claimedRows)
	}
}

func holdClaimWriter(t *testing.T, locker *sql.DB) *sql.Tx {
	t.Helper()
	tx, err := locker.BeginTx(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tx.ExecContext(
		t.Context(),
		"UPDATE agents SET updated_at=updated_at WHERE id='race-agent'",
	); err != nil {
		_ = tx.Rollback()
		t.Fatal(err)
	}
	return tx
}

type claimRetryFaultConnector struct {
	base       driver.Driver
	dsn        string
	fired      atomic.Bool
	onRollback func()
}

func (c *claimRetryFaultConnector) Connect(
	context.Context,
) (driver.Conn, error) {
	raw, err := c.base.Open(c.dsn)
	if err != nil {
		return nil, err
	}
	return &claimRetryFaultConn{Conn: raw, parent: c}, nil
}

func (c *claimRetryFaultConnector) Driver() driver.Driver { return c.base }

type claimRetryFaultConn struct {
	driver.Conn
	parent  *claimRetryFaultConnector
	faulted bool
}

func (c *claimRetryFaultConn) BeginTx(
	ctx context.Context,
	opts driver.TxOptions,
) (driver.Tx, error) {
	tx, err := c.Conn.(driver.ConnBeginTx).BeginTx(ctx, opts)
	if err != nil {
		return nil, err
	}
	return &claimRetryFaultTx{Tx: tx, conn: c}, nil
}

func (c *claimRetryFaultConn) ExecContext(
	ctx context.Context,
	query string,
	args []driver.NamedValue,
) (driver.Result, error) {
	if strings.Contains(query, "ReleaseCompletedStepRetrySlots") &&
		c.parent.fired.CompareAndSwap(false, true) {
		c.faulted = true
		return nil, sqliteCodeError(5)
	}
	return c.Conn.(driver.ExecerContext).ExecContext(ctx, query, args)
}

func (c *claimRetryFaultConn) QueryContext(
	ctx context.Context,
	query string,
	args []driver.NamedValue,
) (driver.Rows, error) {
	return c.Conn.(driver.QueryerContext).QueryContext(ctx, query, args)
}

type claimRetryFaultTx struct {
	driver.Tx
	conn *claimRetryFaultConn
}

func (tx *claimRetryFaultTx) Rollback() error {
	err := tx.Tx.Rollback()
	if tx.conn.faulted {
		tx.conn.faulted = false
		if tx.conn.parent.onRollback != nil {
			tx.conn.parent.onRollback()
		}
	}
	return err
}

func TestClaimRemotePayloadResetsClaimOnTxRetry(t *testing.T) {
	for _, kind := range []string{"deployment", "step"} {
		t.Run(kind, func(t *testing.T) {
			engine := newDeploymentCreationEngine(t, "SQLite")
			other, _ := openDeploymentCreationEngine(t, engine)
			created := createLegacyRemoteDeployment(t, other)
			ctx := t.Context()

			if kind == "step" {
				if err := other.SnapshotDeploymentSteps(
					ctx,
					created.ID,
					[]DeploymentStepSnapshot{{
						CreateDeploymentStepParams: db.CreateDeploymentStepParams{
							Name:            "remote",
							ScriptBody:      "echo remote",
							Interpreter:     "bash",
							ExecutionTarget: "agent",
						},
					}},
				); err != nil {
					t.Fatal(err)
				}
				if _, err := other.DB.ExecContext(
					ctx,
					"DELETE FROM remote_deployment_claims WHERE deployment_id=?",
					created.ID,
				); err != nil {
					t.Fatal(err)
				}
				if _, err := other.DB.ExecContext(
					ctx,
					"UPDATE deployments SET status='running', assigned_agent_id=NULL WHERE id=?",
					created.ID,
				); err != nil {
					t.Fatal(err)
				}
				if _, err := other.Queries.AddAgentInterpreter(
					ctx,
					db.AddAgentInterpreterParams{
						AgentID:     "race-agent",
						Interpreter: "bash",
					},
				); err != nil {
					t.Fatal(err)
				}
				if _, err := other.Queries.AddAgentEnvironmentLabel(
					ctx,
					db.AddAgentEnvironmentLabelParams{
						AgentID:       "race-agent",
						EnvironmentID: created.EnvironmentID,
					},
				); err != nil {
					t.Fatal(err)
				}
				if count, err := other.QueueRemoteStepRuns(
					ctx,
					created.ID,
					0,
				); err != nil || count != 1 {
					t.Fatalf("queue step run=%d err=%v", count, err)
				}
			}

			connector := &claimRetryFaultConnector{
				base: other.DB.Driver(),
				dsn:  engine.dsn,
				onRollback: func() {
					var err error
					if kind == "step" {
						_, err = other.DB.ExecContext(
							ctx,
							"UPDATE remote_step_runs SET state='claimed', claim_token_hash=? WHERE deployment_id=?",
							bytes.Repeat([]byte{9}, 32),
							created.ID,
						)
					} else {
						_, err = other.DB.ExecContext(
							ctx,
							`UPDATE remote_deployment_claims
							 SET state='claimed', claim_token_hash=?, ciphertext=?,
							     claim_expires_at=4102444800, last_heartbeat_at=100
							 WHERE deployment_id=?`,
							bytes.Repeat([]byte{9}, 32),
							[]byte("other"),
							created.ID,
						)
					}
					if err != nil {
						t.Errorf("steal claim on rollback: %v", err)
					}
				},
			}
			faultDB := sql.OpenDB(connector)
			t.Cleanup(func() { _ = faultDB.Close() })
			faultDB.SetMaxOpenConns(1)
			claimer := New(faultDB)

			prepare := func(RemotePayloadSnapshot) (RemotePreparedClaim, error) {
				return RemotePreparedClaim{
					Token:      "stale-token",
					TokenHash:  bytes.Repeat([]byte{7}, 32),
					Ciphertext: []byte("sealed"),
				}, nil
			}
			var (
				claim   RemoteClaim
				claimed bool
				err     error
			)
			if kind == "step" {
				claim, claimed, err = claimer.ClaimRemoteStepPayload(
					ctx,
					"race-agent",
					prepare,
				)
			} else {
				claim, claimed, err = claimer.ClaimRemoteDeploymentPayload(
					ctx,
					"race-agent",
					prepare,
				)
			}
			if err != nil {
				t.Fatalf("claim retry err = %v", err)
			}
			if !connector.fired.Load() {
				t.Fatal("expected injected tx retry fault to fire")
			}
			if claimed || claim.DeploymentID != 0 || claim.Token != "" {
				t.Fatalf(
					"rolled-back claim leaked across tx retry: claimed=%v claim=%+v",
					claimed,
					claim,
				)
			}
		})
	}
}
