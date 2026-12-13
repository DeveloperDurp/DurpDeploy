package repository

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"durpdeploy/internal/artifact"
	"durpdeploy/internal/containerenv"
	"durpdeploy/internal/db"
	"durpdeploy/internal/migrate"
	"durpdeploy/internal/secret"
)

const testRunbookStepJSON = `[{"name":"check","script_body":"true",` +
	`"container_image":"harbor.durp.info/dockerhub/library/alpine:3.20"}]`

func TestPrepareAndInsertReleaseVariablesParityAcrossDatabases(t *testing.T) {
	forEachDeploymentCreationEngine(t, func(t *testing.T, name string) {
		repo, _ := openDeploymentCreationEngine(
			t,
			newDeploymentCreationEngine(t, name),
		)
		setTestSecretBox(t, repo)
		ctx := t.Context()

		project, err := repo.Queries.CreateProject(
			ctx,
			db.CreateProjectParams{Name: "var-snapshot-parity"},
		)
		if err != nil {
			t.Fatal(err)
		}
		env, err := repo.Queries.CreateEnvironment(
			ctx,
			db.CreateEnvironmentParams{Name: "var-snapshot-env"},
		)
		if err != nil {
			t.Fatal(err)
		}

		seedSnapshotParityVariables(t, repo, project.ID, env.ID)
		expected, err := repo.ListVariablesByProject(ctx, project.ID)
		if err != nil {
			t.Fatal(err)
		}
		if len(expected) != 6 {
			t.Fatalf("expected 6 seeded variables, got %d", len(expected))
		}

		prepared, err := repo.PrepareReleaseVariables(ctx, project.ID)
		if err != nil {
			t.Fatal(err)
		}
		assertPreparedMatchesSource(t, repo, prepared, expected)

		// Reuse prepared rows across two releases without mutating ReleaseID.
		first, err := repo.Queries.CreateRelease(ctx, db.CreateReleaseParams{
			ProjectID: project.ID, Version: "v1.0.0", StepsJson: "[]",
		})
		if err != nil {
			t.Fatal(err)
		}
		second, err := repo.Queries.CreateRelease(ctx, db.CreateReleaseParams{
			ProjectID: project.ID, Version: "v1.0.1", StepsJson: "[]",
		})
		if err != nil {
			t.Fatal(err)
		}
		for _, releaseID := range []int64{first.ID, second.ID} {
			err = repo.WithTx(ctx, func(q *db.Queries) error {
				return InsertPreparedReleaseVariables(
					ctx,
					q,
					releaseID,
					prepared,
				)
			})
			if err != nil {
				t.Fatal(err)
			}
		}
		for i, row := range prepared {
			if row.ReleaseID != 0 {
				t.Fatalf("prepared[%d].ReleaseID mutated to %d", i,
					row.ReleaseID)
			}
		}
		assertStoredReleaseVariables(t, repo, first.ID, expected)
		assertStoredReleaseVariables(t, repo, second.ID, expected)

		_, version, err := repo.SaveRunbook(ctx, RunbookSave{
			ProjectID: project.ID,
			Name:      "snapshot-parity-runbook",
			StepsJSON: testRunbookStepJSON,
		})
		if err != nil {
			t.Fatal(err)
		}
		assertStoredReleaseVariables(t, repo, version.ReleaseID, expected)
	})
}

func TestPrepareReleaseVariablesRejectsLegacyReservedNames(t *testing.T) {
	tests := []struct {
		name     string
		variable string
		want     error
	}{
		{
			name:     "artifact path",
			variable: artifact.PathVariable,
			want:     ErrArtifactPathReserved,
		},
		{
			name:     "stage variable",
			variable: containerenv.StageVariable,
			want:     containerenv.ErrReserved,
		},
		{
			name:     "approved variable",
			variable: containerenv.ApprovedVariable,
			want:     containerenv.ErrReserved,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			repo := newLocalSnapshotTestRepo(t)
			ctx := t.Context()
			project, err := repo.Queries.CreateProject(
				ctx,
				db.CreateProjectParams{Name: "reserved-" + tc.name},
			)
			if err != nil {
				t.Fatal(err)
			}
			// Seed legacy reserved row directly through sqlc queries.
			encrypted, err := repo.EncryptValue(
				sql.NullString{String: "legacy", Valid: true},
			)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := repo.Queries.CreateVariable(
				ctx,
				db.CreateVariableParams{
					ProjectID: project.ID,
					Name:      tc.variable,
					Value:     encrypted,
				},
			); err != nil {
				t.Fatal(err)
			}

			_, err = repo.PrepareReleaseVariables(ctx, project.ID)
			if !errors.Is(err, tc.want) {
				t.Fatalf("PrepareReleaseVariables err=%v, want %v",
					err, tc.want)
			}
			if err.Error() != tc.want.Error() {
				t.Fatalf("PrepareReleaseVariables wrapped err=%q, want %q",
					err.Error(), tc.want.Error())
			}

			_, _, err = repo.SaveRunbook(ctx, RunbookSave{
				ProjectID: project.ID,
				Name:      "reserved-runbook",
				StepsJSON: testRunbookStepJSON,
			})
			if !errors.Is(err, tc.want) {
				t.Fatalf("SaveRunbook err=%v, want %v", err, tc.want)
			}
			if err.Error() != tc.want.Error() {
				t.Fatalf("SaveRunbook wrapped reserved err=%q, want %q",
					err.Error(), tc.want.Error())
			}
		})
	}
}

func TestSaveRunbookBusyRetryPreparesVariablesOnce(t *testing.T) {
	hook := &snapshotDriverHook{busyOnInsertOnce: true}
	repo := openHookedSnapshotRepo(t, hook)
	ctx := t.Context()

	project, err := repo.Queries.CreateProject(
		ctx,
		db.CreateProjectParams{Name: "busy-retry-project"},
	)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := repo.CreateVariable(ctx, db.CreateVariableParams{
		ProjectID: project.ID,
		Name:      "RETRY_SECRET",
		Value:     sql.NullString{String: "secret-once", Valid: true},
		Secret:    1,
	}); err != nil {
		t.Fatal(err)
	}

	hook.reset()
	_, version, err := repo.SaveRunbook(ctx, RunbookSave{
		ProjectID: project.ID,
		Name:      "retry-runbook",
		StepsJSON: testRunbookStepJSON,
	})
	if err != nil {
		t.Fatalf("SaveRunbook after busy retry: %v", err)
	}

	preTxReads, txReads, attemptedValues := hook.snapshot()
	if preTxReads != 1 {
		t.Fatalf("pre-tx ListVariablesByProject reads = %d, want 1", preTxReads)
	}
	if txReads != 1 {
		t.Fatalf("tx SyncRotatedReleaseCredentials reads = %d, want 1",
			txReads)
	}
	if len(attemptedValues) != 2 {
		t.Fatalf("CreateReleaseVariable attempts = %d, want 2",
			len(attemptedValues))
	}
	if attemptedValues[0] != attemptedValues[1] {
		t.Fatalf("ciphertext changed across retries: %q != %q",
			attemptedValues[0], attemptedValues[1])
	}
	if strings.Contains(attemptedValues[0], "secret-once") {
		t.Fatalf("attempted value was not encrypted: %q", attemptedValues[0])
	}

	vars, err := repo.ListReleaseVariablesByRelease(ctx, version.ReleaseID)
	if err != nil {
		t.Fatal(err)
	}
	if len(vars) != 1 || !vars[0].Value.Valid ||
		vars[0].Value.String != "secret-once" {
		t.Fatalf("stored vars = %+v, want secret-once", vars)
	}
}

func TestSaveRunbookInsertFailureRollsBackAndPreservesErrorContext(
	t *testing.T,
) {
	hook := &snapshotDriverHook{}
	repo := openHookedSnapshotRepo(t, hook)
	ctx := t.Context()

	project, err := repo.Queries.CreateProject(
		ctx,
		db.CreateProjectParams{Name: "rollback-project"},
	)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := repo.CreateVariable(ctx, db.CreateVariableParams{
		ProjectID: project.ID,
		Name:      "FIRST_VAR",
		Value:     sql.NullString{String: "one", Valid: true},
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := repo.CreateVariable(ctx, db.CreateVariableParams{
		ProjectID: project.ID,
		Name:      "SECOND_VAR",
		Value:     sql.NullString{String: "two", Valid: true},
	}); err != nil {
		t.Fatal(err)
	}

	// Verify list-variables error context is preserved.
	listErr := errors.New("injected list failure")
	hook.setListErr(listErr)
	_, _, err = repo.SaveRunbook(ctx, RunbookSave{
		ProjectID: project.ID,
		Name:      "list-err-runbook",
		StepsJSON: testRunbookStepJSON,
	})
	if !errors.Is(err, listErr) ||
		!strings.HasPrefix(err.Error(), "list variables: ") {
		t.Fatalf("SaveRunbook list err = %v, want list variables prefix", err)
	}
	hook.setListErr(nil)

	// Fail on the second variable insert during initial runbook creation.
	insertErr := errors.New("injected insert failure")
	hook.setInsertFailAt(2, insertErr)
	_, _, err = repo.SaveRunbook(ctx, RunbookSave{
		ProjectID: project.ID,
		Name:      "rolled-back-runbook",
		StepsJSON: testRunbookStepJSON,
	})
	if !errors.Is(err, insertErr) ||
		!strings.HasPrefix(err.Error(), "save runbook: ") {
		t.Fatalf("SaveRunbook insert err = %v, want save runbook prefix", err)
	}
	assertRowCount(t, repo.DB, "SELECT COUNT(*) FROM runbooks", 0)
	assertRowCount(t, repo.DB, "SELECT COUNT(*) FROM runbook_versions", 0)
	assertRowCount(t, repo.DB, "SELECT COUNT(*) FROM releases", 0)
	assertRowCount(t, repo.DB, "SELECT COUNT(*) FROM release_variables", 0)

	// Create version 1 cleanly, then fail version 2 insertion and confirm v1
	// remains untouched with no v2 release or variables leaked.
	hook.setInsertFailAt(0, nil)
	book, first, err := repo.SaveRunbook(ctx, RunbookSave{
		ProjectID: project.ID,
		Name:      "versioned-runbook",
		StepsJSON: testRunbookStepJSON,
	})
	if err != nil {
		t.Fatal(err)
	}

	hook.setInsertFailAt(2, insertErr)
	_, _, err = repo.SaveRunbook(ctx, RunbookSave{
		ProjectID: project.ID,
		RunbookID: book.ID,
		StepsJSON: testRunbookStepJSON,
	})
	if !errors.Is(err, insertErr) {
		t.Fatalf("SaveRunbook v2 insert err = %v, want %v", err, insertErr)
	}
	assertRowCount(t, repo.DB, "SELECT COUNT(*) FROM runbooks", 1)
	assertRowCount(t, repo.DB, "SELECT COUNT(*) FROM runbook_versions", 1)
	assertRowCount(t, repo.DB, "SELECT COUNT(*) FROM releases", 1)
	assertRowCount(t, repo.DB, "SELECT COUNT(*) FROM release_variables", 2)
	latest, err := repo.Queries.GetLatestRunbookVersion(ctx, book.ID)
	if err != nil || latest.ID != first.ID || latest.Version != 1 {
		t.Fatalf("latest version = %+v (err=%v), want v1 (%d)",
			latest, err, first.ID)
	}
}

func setTestSecretBox(t *testing.T, repo *Repository) {
	t.Helper()
	box, err := secret.NewBox(make([]byte, 32))
	if err != nil {
		t.Fatal(err)
	}
	repo.SetSecretBox(box)
}

func newLocalSnapshotTestRepo(t *testing.T) *Repository {
	t.Helper()
	dsn := filepath.Join(t.TempDir(), "snapshot.db") +
		"?_pragma=foreign_keys(1)&_pragma=busy_timeout(5000)"
	conn, err := migrate.Run(dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	repo := New(conn)
	setTestSecretBox(t, repo)
	return repo
}

func seedSnapshotParityVariables(
	t *testing.T,
	repo *Repository,
	projectID, envID int64,
) {
	t.Helper()
	ctx := t.Context()
	envScope := sql.NullInt64{Int64: envID, Valid: true}
	inputs := []struct {
		params   db.CreateVariableParams
		helmPath string
	}{
		{
			params: db.CreateVariableParams{
				ProjectID: projectID,
				Name:      "NULL_GLOBAL",
				Value:     sql.NullString{Valid: false},
			},
		},
		{
			params: db.CreateVariableParams{
				ProjectID: projectID,
				Name:      "EMPTY_GLOBAL",
				Value:     sql.NullString{String: "", Valid: true},
			},
		},
		{
			params: db.CreateVariableParams{
				ProjectID: projectID,
				Name:      "IMAGE_TAG",
				Value:     sql.NullString{String: "1.2.3", Valid: true},
			},
			helmPath: "image.tag",
		},
		{
			params: db.CreateVariableParams{
				ProjectID: projectID,
				Name:      "GLOBAL_SECRET",
				Value:     sql.NullString{String: "top-secret", Valid: true},
				Secret:    1,
			},
		},
		{
			params: db.CreateVariableParams{
				ProjectID:     projectID,
				Name:          "ENV_PLAIN",
				Value:         sql.NullString{String: "env-val", Valid: true},
				EnvironmentID: envScope,
			},
		},
		{
			params: db.CreateVariableParams{
				ProjectID: projectID,
				Name:      "ENV_SECRET",
				Value: sql.NullString{
					String: "env-secret",
					Valid:  true,
				},
				EnvironmentID: envScope,
				Secret:        1,
			},
		},
	}
	for _, in := range inputs {
		created, err := repo.CreateVariable(ctx, in.params)
		if err != nil {
			t.Fatal(err)
		}
		if in.helmPath != "" {
			if _, err := repo.DB.ExecContext(
				ctx,
				"UPDATE variables SET helm_path = ? WHERE id = ?",
				in.helmPath,
				created.ID,
			); err != nil {
				t.Fatal(err)
			}
		}
	}
}

func assertPreparedMatchesSource(
	t *testing.T,
	repo *Repository,
	prepared []db.CreateReleaseVariableParams,
	expected []db.Variable,
) {
	t.Helper()
	if len(prepared) != len(expected) {
		t.Fatalf("prepared len=%d, want %d", len(prepared), len(expected))
	}
	for i, want := range expected {
		got := prepared[i]
		if got.ReleaseID != 0 {
			t.Fatalf("prepared[%d].ReleaseID=%d, want 0", i, got.ReleaseID)
		}
		if got.Name != want.Name ||
			got.EnvironmentID != want.EnvironmentID ||
			got.Secret != want.Secret ||
			got.HelmPath != want.HelmPath ||
			got.Value.Valid != want.Value.Valid {
			t.Fatalf("prepared[%d]=%+v, want metadata from %+v", i, got, want)
		}
		if want.Value.Valid {
			if want.Value.String != "" &&
				got.Value.String == want.Value.String {
				t.Fatalf("prepared[%d] (%s) value not encrypted", i, got.Name)
			}
			plain, err := repo.decryptValue(got.Value)
			if err != nil {
				t.Fatalf("decrypt prepared[%d]: %v", i, err)
			}
			if plain != want.Value {
				t.Fatalf("prepared[%d] plain=%+v, want %+v",
					i, plain, want.Value)
			}
		}
	}
}

func assertStoredReleaseVariables(
	t *testing.T,
	repo *Repository,
	releaseID int64,
	expected []db.Variable,
) {
	t.Helper()
	rows, err := repo.DB.QueryContext(
		t.Context(),
		"SELECT name, value, environment_id, secret, helm_path "+
			"FROM release_variables WHERE release_id = ? ORDER BY id ASC",
		releaseID,
	)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rows.Close() }()

	var stored []db.ReleaseVariable
	for rows.Next() {
		var row db.ReleaseVariable
		if err := rows.Scan(
			&row.Name,
			&row.Value,
			&row.EnvironmentID,
			&row.Secret,
			&row.HelmPath,
		); err != nil {
			t.Fatal(err)
		}
		stored = append(stored, row)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if len(stored) != len(expected) {
		t.Fatalf("stored len=%d, want %d", len(stored), len(expected))
	}
	for i, want := range expected {
		got := stored[i]
		if got.Name != want.Name ||
			got.EnvironmentID != want.EnvironmentID ||
			got.Secret != want.Secret ||
			got.HelmPath != want.HelmPath ||
			got.Value.Valid != want.Value.Valid {
			t.Fatalf("stored[%d]=%+v, want metadata from %+v", i, got, want)
		}
		if want.Value.Valid {
			if want.Value.String != "" &&
				got.Value.String == want.Value.String {
				t.Fatalf("stored[%d] (%s) was not encrypted at rest",
					i, got.Name)
			}
			plain, err := repo.decryptValue(got.Value)
			if err != nil {
				t.Fatalf("decrypt stored[%d]: %v", i, err)
			}
			if plain != want.Value {
				t.Fatalf("stored[%d] plain=%+v, want %+v", i, plain, want.Value)
			}
		}
	}
}

func assertRowCount(t *testing.T, conn *sql.DB, query string, want int) {
	t.Helper()
	var count int
	if err := conn.QueryRowContext(t.Context(), query).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != want {
		t.Fatalf("%s = %d, want %d", query, count, want)
	}
}

type snapshotDriverHook struct {
	mu               sync.Mutex
	busyOnInsertOnce bool
	busyInjected     bool
	insertFailAt     int
	insertErr        error
	listErr          error
	preTxListReads   int
	txListReads      int
	insertAttempts   int
	insertValues     []string
}

func (h *snapshotDriverHook) reset() {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.preTxListReads = 0
	h.txListReads = 0
	h.insertAttempts = 0
	h.insertValues = nil
	h.busyInjected = false
}

func (h *snapshotDriverHook) setListErr(err error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.listErr = err
}

func (h *snapshotDriverHook) setInsertFailAt(at int, err error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.insertAttempts = 0
	h.insertFailAt = at
	h.insertErr = err
}

func (h *snapshotDriverHook) snapshot() (int, int, []string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	values := append([]string(nil), h.insertValues...)
	return h.preTxListReads, h.txListReads, values
}

func (h *snapshotDriverHook) intercept(
	inTx bool,
	query string,
	args []driver.NamedValue,
) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	if strings.Contains(query, "-- name: ListVariablesByProject :many") {
		if inTx {
			h.txListReads++
		} else {
			h.preTxListReads++
		}
		if h.listErr != nil {
			return h.listErr
		}
	}
	if strings.Contains(query, "-- name: CreateReleaseVariable :one") {
		h.insertAttempts++
		if len(args) > 2 {
			if value, ok := args[2].Value.(string); ok {
				h.insertValues = append(h.insertValues, value)
			}
		}
		if h.busyOnInsertOnce && !h.busyInjected {
			h.busyInjected = true
			return sqliteCodeError(5)
		}
		if h.insertFailAt > 0 && h.insertAttempts == h.insertFailAt {
			return h.insertErr
		}
	}
	return nil
}

type snapshotHookConnector struct {
	upstream driver.Driver
	dsn      string
	hook     *snapshotDriverHook
}

func (c snapshotHookConnector) Driver() driver.Driver { return c.upstream }

func (c snapshotHookConnector) Connect(
	ctx context.Context,
) (driver.Conn, error) {
	var (
		conn driver.Conn
		err  error
	)
	if upstream, ok := c.upstream.(driver.DriverContext); ok {
		connector, openErr := upstream.OpenConnector(c.dsn)
		if openErr != nil {
			return nil, openErr
		}
		conn, err = connector.Connect(ctx)
	} else {
		conn, err = c.upstream.Open(c.dsn)
	}
	if err != nil {
		return nil, err
	}
	return &snapshotHookConn{Conn: conn, hook: c.hook}, nil
}

type snapshotHookConn struct {
	driver.Conn
	hook *snapshotDriverHook
	inTx bool
}

type snapshotHookTx struct {
	driver.Tx
	conn *snapshotHookConn
}

func (t *snapshotHookTx) Commit() error {
	t.conn.inTx = false
	return t.Tx.Commit()
}

func (t *snapshotHookTx) Rollback() error {
	t.conn.inTx = false
	return t.Tx.Rollback()
}

func (c *snapshotHookConn) BeginTx(
	ctx context.Context,
	opts driver.TxOptions,
) (driver.Tx, error) {
	tx, err := c.Conn.(driver.ConnBeginTx).BeginTx(ctx, opts)
	if err != nil {
		return nil, err
	}
	c.inTx = true
	return &snapshotHookTx{Tx: tx, conn: c}, nil
}

func (c *snapshotHookConn) CheckNamedValue(value *driver.NamedValue) error {
	if checker, ok := c.Conn.(driver.NamedValueChecker); ok {
		return checker.CheckNamedValue(value)
	}
	return driver.ErrSkip
}

func (c *snapshotHookConn) ResetSession(ctx context.Context) error {
	if reset, ok := c.Conn.(driver.SessionResetter); ok {
		return reset.ResetSession(ctx)
	}
	return nil
}

func (c *snapshotHookConn) ExecContext(
	ctx context.Context,
	query string,
	args []driver.NamedValue,
) (driver.Result, error) {
	return c.Conn.(driver.ExecerContext).ExecContext(ctx, query, args)
}

func (c *snapshotHookConn) QueryContext(
	ctx context.Context,
	query string,
	args []driver.NamedValue,
) (driver.Rows, error) {
	if err := c.hook.intercept(c.inTx, query, args); err != nil {
		return nil, err
	}
	return c.Conn.(driver.QueryerContext).QueryContext(ctx, query, args)
}

func openHookedSnapshotRepo(
	t *testing.T,
	hook *snapshotDriverHook,
) *Repository {
	t.Helper()
	dsn := filepath.Join(t.TempDir(), "hooked.db") +
		"?_pragma=foreign_keys(1)&_pragma=busy_timeout(5000)"
	base, err := migrate.Run(dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = base.Close() })
	conn := sql.OpenDB(snapshotHookConnector{
		upstream: base.Driver(),
		dsn:      dsn,
		hook:     hook,
	})
	t.Cleanup(func() { _ = conn.Close() })
	repo := New(conn)
	setTestSecretBox(t, repo)
	return repo
}
