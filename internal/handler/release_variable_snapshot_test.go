package handler_test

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
	"durpdeploy/internal/handler"
	"durpdeploy/internal/repository"
	"durpdeploy/internal/secret"
	"durpdeploy/internal/testutil/sqlitefixture"
)

func TestReleaseSnapshotVariableParityReservedAndRollback(t *testing.T) {
	hook := &releaseVarInsertHook{}
	repo := openHookedReleaseRepo(t, hook)
	ctx := t.Context()

	project, err := repo.Queries.CreateProject(
		ctx,
		db.CreateProjectParams{Name: "release-var-snapshot"},
	)
	if err != nil {
		t.Fatal(err)
	}
	env, err := repo.Queries.CreateEnvironment(
		ctx,
		db.CreateEnvironmentParams{Name: "release-var-env"},
	)
	if err != nil {
		t.Fatal(err)
	}
	step, err := repo.CreateStepWithPlacement(
		ctx,
		db.CreateStepParams{
			ProjectID:      project.ID,
			Name:           "deploy",
			ScriptBody:     "echo v1",
			Interpreter:    "bash",
			ContainerImage: "harbor.durp.info/dockerhub/library/alpine:3.20",
		},
		"local",
		nil,
	)
	if err != nil {
		t.Fatal(err)
	}

	envScope := sql.NullInt64{Int64: env.ID, Valid: true}
	seedVars := []struct {
		params   db.CreateVariableParams
		helmPath string
	}{
		{
			params: db.CreateVariableParams{
				ProjectID: project.ID,
				Name:      "NULL_VAR",
				Value:     sql.NullString{Valid: false},
			},
		},
		{
			params: db.CreateVariableParams{
				ProjectID: project.ID,
				Name:      "EMPTY_VAR",
				Value:     sql.NullString{String: "", Valid: true},
			},
		},
		{
			params: db.CreateVariableParams{
				ProjectID: project.ID,
				Name:      "IMAGE_TAG",
				Value:     sql.NullString{String: "v1", Valid: true},
			},
			helmPath: "image.tag",
		},
		{
			params: db.CreateVariableParams{
				ProjectID:     project.ID,
				Name:          "ENV_SECRET",
				Value:         sql.NullString{String: "env-s1", Valid: true},
				EnvironmentID: envScope,
				Secret:        1,
			},
		},
	}
	var updatedTarget db.Variable
	for _, item := range seedVars {
		created, err := repo.CreateVariable(ctx, item.params)
		if err != nil {
			t.Fatal(err)
		}
		if item.helmPath != "" {
			if _, err := repo.DB.ExecContext(
				ctx,
				"UPDATE variables SET helm_path = ? WHERE id = ?",
				item.helmPath,
				created.ID,
			); err != nil {
				t.Fatal(err)
			}
			updatedTarget = created
		}
	}

	// Creation insertion failure rolls back release and variables.
	insertErr := errors.New("injected release variable insert failure")
	hook.failAt(2, insertErr)
	if _, err := handler.CreateReleaseSnapshot(
		ctx, repo, project.ID, "v0.1.0",
	); !errors.Is(err, insertErr) {
		t.Fatalf("CreateReleaseSnapshot err=%v, want %v", err, insertErr)
	}
	assertHandlerRowCount(t, repo.DB, "SELECT COUNT(*) FROM releases", 0)
	assertHandlerRowCount(
		t, repo.DB, "SELECT COUNT(*) FROM release_variables", 0,
	)

	// Clean creation preserves ordering, null validity, encryption, scope, and
	// HelmPath.
	hook.failAt(0, nil)
	expected, err := repo.ListVariablesByProject(ctx, project.ID)
	if err != nil {
		t.Fatal(err)
	}
	release, err := handler.CreateReleaseSnapshot(
		ctx, repo, project.ID, "v1.0.0",
	)
	if err != nil {
		t.Fatal(err)
	}
	assertHandlerReleaseVariables(t, repo, release.ID, expected)

	// Update step and variable, then fail insertion during refresh and confirm
	// original release steps and variables remain intact.
	if _, err := repo.Queries.UpdateStep(ctx, db.UpdateStepParams{
		ID:             step.ID,
		Name:           step.Name,
		ScriptBody:     "echo v2",
		SortOrder:      step.SortOrder,
		TimeoutSeconds: step.TimeoutSeconds,
		MaxRetries:     step.MaxRetries,
		Interpreter:    step.Interpreter,
		ContainerImage: step.ContainerImage,
		VariableNames:  step.VariableNames,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := repo.UpdateVariable(ctx, db.UpdateVariableParams{
		ID:            updatedTarget.ID,
		Name:          updatedTarget.Name,
		Value:         sql.NullString{String: "v2", Valid: true},
		EnvironmentID: updatedTarget.EnvironmentID,
		Secret:        updatedTarget.Secret,
	}); err != nil {
		t.Fatal(err)
	}

	hook.failAt(2, insertErr)
	if _, err := handler.RefreshReleaseSnapshot(
		ctx, repo, release,
	); !errors.Is(err, insertErr) {
		t.Fatalf("RefreshReleaseSnapshot err=%v, want %v", err, insertErr)
	}
	unchanged, err := repo.Queries.GetRelease(ctx, release.ID)
	if err != nil {
		t.Fatal(err)
	}
	if unchanged.StepsJson != release.StepsJson {
		t.Fatalf("failed refresh mutated release steps_json")
	}
	assertHandlerReleaseVariables(t, repo, release.ID, expected)

	// Clean refresh updates variables to the current project state.
	hook.failAt(0, nil)
	refreshedExpected, err := repo.ListVariablesByProject(ctx, project.ID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := handler.RefreshReleaseSnapshot(ctx, repo, release); err != nil {
		t.Fatal(err)
	}
	assertHandlerReleaseVariables(t, repo, release.ID, refreshedExpected)

	// Legacy reserved names seeded directly are rejected unwrapped by both
	// create and refresh.
	reservedCases := []struct {
		name string
		want error
	}{
		{name: artifact.PathVariable, want: repository.ErrArtifactPathReserved},
		{name: containerenv.StageVariable, want: containerenv.ErrReserved},
		{name: containerenv.ApprovedVariable, want: containerenv.ErrReserved},
	}
	for _, tc := range reservedCases {
		encrypted, err := repo.EncryptValue(
			sql.NullString{String: "legacy", Valid: true},
		)
		if err != nil {
			t.Fatal(err)
		}
		seeded, err := repo.Queries.CreateVariable(ctx, db.CreateVariableParams{
			ProjectID: project.ID,
			Name:      tc.name,
			Value:     encrypted,
		})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := handler.CreateReleaseSnapshot(
			ctx, repo, project.ID, "v-reserved-"+tc.name,
		); !errors.Is(err, tc.want) || err.Error() != tc.want.Error() {
			t.Fatalf("create reserved %s err=%v, want %v",
				tc.name, err, tc.want)
		}
		if _, err := handler.RefreshReleaseSnapshot(
			ctx, repo, release,
		); !errors.Is(err, tc.want) || err.Error() != tc.want.Error() {
			t.Fatalf("refresh reserved %s err=%v, want %v",
				tc.name, err, tc.want)
		}
		if err := repo.Queries.DeleteVariable(ctx, seeded.ID); err != nil {
			t.Fatal(err)
		}
	}
}

func assertHandlerReleaseVariables(
	t *testing.T,
	repo *repository.Repository,
	releaseID int64,
	expected []db.Variable,
) {
	t.Helper()
	decrypted, err := repo.ListReleaseVariablesByRelease(t.Context(), releaseID)
	if err != nil {
		t.Fatal(err)
	}
	if len(decrypted) != len(expected) {
		t.Fatalf("release variables len=%d, want %d",
			len(decrypted), len(expected))
	}
	byName := make(map[string]db.ReleaseVariable, len(decrypted))
	for _, row := range decrypted {
		byName[row.Name] = row
	}

	rawRows, err := repo.DB.QueryContext(
		t.Context(),
		"SELECT name, value, environment_id, secret, helm_path "+
			"FROM release_variables WHERE release_id = ? ORDER BY id ASC",
		releaseID,
	)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rawRows.Close() }()

	index := 0
	for rawRows.Next() {
		var raw db.ReleaseVariable
		if err := rawRows.Scan(
			&raw.Name,
			&raw.Value,
			&raw.EnvironmentID,
			&raw.Secret,
			&raw.HelmPath,
		); err != nil {
			t.Fatal(err)
		}
		want := expected[index]
		index++
		if raw.Name != want.Name ||
			raw.EnvironmentID != want.EnvironmentID ||
			raw.Secret != want.Secret ||
			raw.HelmPath != want.HelmPath ||
			raw.Value.Valid != want.Value.Valid {
			t.Fatalf("row[%d]=%+v, want metadata from %+v", index-1, raw, want)
		}
		if want.Value.Valid && want.Value.String != "" &&
			raw.Value.String == want.Value.String {
			t.Fatalf("row[%d] (%s) stored plaintext", index-1, raw.Name)
		}
		gotPlain := byName[want.Name]
		if gotPlain.Value != want.Value {
			t.Fatalf("decrypted %s=%+v, want %+v",
				want.Name, gotPlain.Value, want.Value)
		}
	}
	if err := rawRows.Err(); err != nil {
		t.Fatal(err)
	}
	if index != len(expected) {
		t.Fatalf("scanned %d rows, want %d", index, len(expected))
	}
}

func assertHandlerRowCount(
	t *testing.T,
	conn *sql.DB,
	query string,
	want int,
) {
	t.Helper()
	var count int
	if err := conn.QueryRowContext(t.Context(), query).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != want {
		t.Fatalf("%s = %d, want %d", query, count, want)
	}
}

type releaseVarInsertHook struct {
	mu       sync.Mutex
	attempts int
	failAtN  int
	err      error
}

func (h *releaseVarInsertHook) failAt(n int, err error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.attempts = 0
	h.failAtN = n
	h.err = err
}

func (h *releaseVarInsertHook) intercept(query string) error {
	if !strings.Contains(query, "-- name: CreateReleaseVariable :one") {
		return nil
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	h.attempts++
	if h.failAtN > 0 && h.attempts == h.failAtN {
		return h.err
	}
	return nil
}

type releaseVarHookConnector struct {
	upstream driver.Driver
	dsn      string
	hook     *releaseVarInsertHook
}

func (c releaseVarHookConnector) Driver() driver.Driver { return c.upstream }

func (c releaseVarHookConnector) Connect(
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
	return &releaseVarHookConn{Conn: conn, hook: c.hook}, nil
}

type releaseVarHookConn struct {
	driver.Conn
	hook *releaseVarInsertHook
}

func (c *releaseVarHookConn) BeginTx(
	ctx context.Context,
	opts driver.TxOptions,
) (driver.Tx, error) {
	return c.Conn.(driver.ConnBeginTx).BeginTx(ctx, opts)
}

func (c *releaseVarHookConn) CheckNamedValue(value *driver.NamedValue) error {
	if checker, ok := c.Conn.(driver.NamedValueChecker); ok {
		return checker.CheckNamedValue(value)
	}
	return driver.ErrSkip
}

func (c *releaseVarHookConn) ResetSession(ctx context.Context) error {
	if reset, ok := c.Conn.(driver.SessionResetter); ok {
		return reset.ResetSession(ctx)
	}
	return nil
}

func (c *releaseVarHookConn) ExecContext(
	ctx context.Context,
	query string,
	args []driver.NamedValue,
) (driver.Result, error) {
	return c.Conn.(driver.ExecerContext).ExecContext(ctx, query, args)
}

func (c *releaseVarHookConn) QueryContext(
	ctx context.Context,
	query string,
	args []driver.NamedValue,
) (driver.Rows, error) {
	if err := c.hook.intercept(query); err != nil {
		return nil, err
	}
	return c.Conn.(driver.QueryerContext).QueryContext(ctx, query, args)
}

func openHookedReleaseRepo(
	t *testing.T,
	hook *releaseVarInsertHook,
) *repository.Repository {
	t.Helper()
	dsn := sqlitefixture.DSN(t, filepath.Join(t.TempDir(), "release-var.db"),
		"_pragma=foreign_keys(1)&_pragma=busy_timeout(5000)")
	base, err := sql.Open("sqlite", dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = base.Close() })
	conn := sql.OpenDB(releaseVarHookConnector{
		upstream: base.Driver(),
		dsn:      dsn,
		hook:     hook,
	})
	t.Cleanup(func() { _ = conn.Close() })
	repo := repository.New(conn)
	box, err := secret.NewBox(make([]byte, 32))
	if err != nil {
		t.Fatal(err)
	}
	repo.SetSecretBox(box)
	return repo
}
