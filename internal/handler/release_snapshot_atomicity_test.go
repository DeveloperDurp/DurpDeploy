package handler_test

import (
	"archive/zip"
	"bytes"
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"net/http"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"durpdeploy/internal/agentexecution"
	"durpdeploy/internal/artifact"
	"durpdeploy/internal/db"
	"durpdeploy/internal/handler"
	"durpdeploy/internal/repository"
	"durpdeploy/internal/secret"
	"durpdeploy/internal/testutil"
	"durpdeploy/internal/testutil/sqlitefixture"
)

func TestRefreshReleaseSnapshotRebuildsUnderLockDuringArtifactFetch(
	t *testing.T,
) {
	cases := []struct {
		name           string
		updateStep     bool
		updateSelector bool
		updateVariable bool
	}{
		{
			name:           "step_and_variable",
			updateStep:     true,
			updateSelector: true,
			updateVariable: true,
		},
		{name: "step_only", updateStep: true},
		{name: "selector_only", updateSelector: true},
		{name: "variable_only", updateVariable: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			verifyRefreshDuringArtifactFetch(
				t,
				tc.updateStep,
				tc.updateSelector,
				tc.updateVariable,
			)
		})
	}
}

func verifyRefreshDuringArtifactFetch(
	t *testing.T,
	updateStep, updateSelector, updateVariable bool,
) {
	t.Helper()
	ctx := t.Context()
	repo := openHookedReleaseRepo(t, &releaseVarInsertHook{})

	inFetch := make(chan struct{})
	releaseFetch := make(chan struct{})
	var gateActive atomic.Bool
	payload := testArtifactZIP(t)
	server := testutil.PrivateHTTPSServer(t,
		http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			if gateActive.Load() {
				close(inFetch)
				<-releaseFetch
			}
			if _, err := w.Write(payload); err != nil {
				t.Error(err)
			}
		}),
	)
	t.Cleanup(server.Close)
	repo.ArtifactClient = &artifact.Client{
		HTTP:    server.Client(),
		TempDir: t.TempDir(),
	}

	project, err := repo.Queries.CreateProject(
		ctx,
		db.CreateProjectParams{Name: "refresh-toctou"},
	)
	if err != nil {
		t.Fatal(err)
	}
	source, err := repo.CreatePackageRepository(
		ctx,
		db.CreatePackageRepositoryParams{
			ProjectID:   project.ID,
			Name:        "packages",
			UrlTemplate: server.URL + "/{version}.zip",
			AuthType:    "noauth",
		},
	)
	if err != nil {
		t.Fatal(err)
	}
	if err := repo.SelectArtifactRepository(
		ctx,
		db.SelectProjectArtifactRepositoryParams{
			ProjectID:    project.ID,
			RepositoryID: source.ID,
		},
	); err != nil {
		t.Fatal(err)
	}

	step, err := repo.CreateStepWithPlacement(
		ctx,
		db.CreateStepParams{
			ProjectID:   project.ID,
			Name:        "deploy",
			ScriptBody:  "echo v1",
			Interpreter: "bash",
		},
		"agent",
		[]string{"env-a"},
	)
	if err != nil {
		t.Fatal(err)
	}
	variable, err := repo.CreateVariable(ctx, db.CreateVariableParams{
		ProjectID: project.ID,
		Name:      "APP_VER",
		Value:     sql.NullString{String: "v1", Valid: true},
	})
	if err != nil {
		t.Fatal(err)
	}
	release, err := handler.CreateReleaseSnapshot(
		ctx, repo, project.ID, "1.0.0",
	)
	if err != nil {
		t.Fatal(err)
	}

	gateActive.Store(true)
	type refreshResult struct {
		release db.Release
		err     error
	}
	done := make(chan refreshResult, 1)
	go func() {
		updated, refreshErr := handler.RefreshReleaseSnapshot(
			ctx, repo, release,
		)
		done <- refreshResult{release: updated, err: refreshErr}
	}()

	select {
	case <-inFetch:
	case res := <-done:
		t.Fatalf("RefreshReleaseSnapshot returned before fetch: err=%v",
			res.err)
	}

	wantScript := "echo v1"
	wantSelector := "env-a"
	wantVar := "v1"
	if updateStep || updateSelector {
		script := "echo v1"
		selector := "env-a"
		if updateStep {
			script = "echo v2"
			wantScript = script
		}
		if updateSelector {
			selector = "env-b"
			wantSelector = selector
		}
		if _, err := repo.UpdateStepWithPlacement(
			ctx,
			db.UpdateStepParams{
				ID:             step.ID,
				Name:           step.Name,
				ScriptBody:     script,
				SortOrder:      step.SortOrder,
				TimeoutSeconds: step.TimeoutSeconds,
				MaxRetries:     step.MaxRetries,
				Interpreter:    step.Interpreter,
				ContainerImage: step.ContainerImage,
				VariableNames:  step.VariableNames,
			},
			"agent",
			[]string{selector},
		); err != nil {
			close(releaseFetch)
			t.Fatal(err)
		}
	}
	if updateVariable {
		wantVar = "v2"
		if _, err := repo.UpdateVariable(ctx, db.UpdateVariableParams{
			ID:            variable.ID,
			Name:          variable.Name,
			Value:         sql.NullString{String: "v2", Valid: true},
			EnvironmentID: variable.EnvironmentID,
			Secret:        variable.Secret,
		}); err != nil {
			close(releaseFetch)
			t.Fatal(err)
		}
	}

	close(releaseFetch)
	res := <-done
	if res.err != nil {
		t.Fatalf("RefreshReleaseSnapshot err=%v", res.err)
	}
	if !strings.Contains(res.release.StepsJson, wantScript) {
		t.Fatalf("steps_json=%q, want script %q",
			res.release.StepsJson, wantScript)
	}
	if !strings.Contains(res.release.StepsJson, wantSelector) {
		t.Fatalf("steps_json=%q, want selector %q",
			res.release.StepsJson, wantSelector)
	}
	vars, err := repo.ListReleaseVariablesByRelease(ctx, release.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(vars) != 1 || vars[0].Value.String != wantVar {
		t.Fatalf("release variables=%+v, want APP_VER=%q", vars, wantVar)
	}
	assertHandlerRowCount(
		t,
		repo.DB,
		"SELECT COUNT(*) FROM project_git_steps",
		0,
	)
}

func TestBuildReleaseSnapshotReadsVariablesInSameSerializableTx(t *testing.T) {
	ctx := t.Context()
	dsn := sqlitefixture.DSN(
		t,
		filepath.Join(t.TempDir(), "snapshot-atomicity.db"),
		"_pragma=foreign_keys(1)&_pragma=journal_mode(WAL)&"+
			"_pragma=busy_timeout(5000)",
	)
	base, err := sql.Open("sqlite", dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = base.Close() })

	writerDB, err := sql.Open("sqlite", dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = writerDB.Close() })
	writerRepo := repository.New(writerDB)
	box, err := secret.NewBox(make([]byte, 32))
	if err != nil {
		t.Fatal(err)
	}
	writerRepo.SetSecretBox(box)

	project, err := writerRepo.Queries.CreateProject(
		ctx,
		db.CreateProjectParams{Name: "atomic-snapshot"},
	)
	if err != nil {
		t.Fatal(err)
	}
	step, err := writerRepo.CreateStepWithPlacement(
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
	variable, err := writerRepo.CreateVariable(ctx, db.CreateVariableParams{
		ProjectID: project.ID,
		Name:      "APP_VER",
		Value:     sql.NullString{String: "v1", Valid: true},
	})
	if err != nil {
		t.Fatal(err)
	}

	var (
		mutateOnce sync.Once
		mutateErr  error
	)
	spy := &snapshotTxSpy{
		onAfterListSteps: func() {
			mutateOnce.Do(func() {
				_, err := writerRepo.Queries.UpdateStep(
					ctx,
					db.UpdateStepParams{
						ID:             step.ID,
						Name:           step.Name,
						ScriptBody:     "echo v2",
						SortOrder:      step.SortOrder,
						TimeoutSeconds: step.TimeoutSeconds,
						MaxRetries:     step.MaxRetries,
						Interpreter:    step.Interpreter,
						ContainerImage: step.ContainerImage,
						VariableNames:  step.VariableNames,
					},
				)
				if err != nil {
					mutateErr = err
					return
				}
				_, mutateErr = writerRepo.UpdateVariable(
					ctx,
					db.UpdateVariableParams{
						ID:   variable.ID,
						Name: variable.Name,
						Value: sql.NullString{
							String: "v2",
							Valid:  true,
						},
						EnvironmentID: variable.EnvironmentID,
						Secret:        variable.Secret,
					},
				)
			})
		},
	}
	conn := sql.OpenDB(snapshotTxSpyConnector{
		upstream: base.Driver(),
		dsn:      dsn,
		spy:      spy,
	})
	t.Cleanup(func() { _ = conn.Close() })
	repo := repository.New(conn)
	repo.SetSecretBox(box)

	release, err := handler.CreateReleaseSnapshot(
		ctx, repo, project.ID, "1.0.0",
	)
	if err != nil {
		t.Fatalf("CreateReleaseSnapshot err=%v", err)
	}
	if mutateErr != nil {
		t.Fatalf("concurrent mutation err=%v", mutateErr)
	}
	stepsTxID, stepsIso, varsTxID, varsIso := spy.snapshotTxInfo()
	if stepsTxID == 0 || varsTxID == 0 {
		t.Fatalf("expected both reads in tx, got steps=%d vars=%d",
			stepsTxID, varsTxID)
	}
	if stepsTxID != varsTxID {
		t.Fatalf("ListStepsByProject tx=%d != ListVariablesByProject tx=%d",
			stepsTxID, varsTxID)
	}
	if stepsIso != driver.IsolationLevel(sql.LevelSerializable) ||
		varsIso != driver.IsolationLevel(sql.LevelSerializable) {
		t.Fatalf("isolation steps=%v vars=%v, want serializable",
			stepsIso, varsIso)
	}
	if !strings.Contains(release.StepsJson, "echo v1") {
		t.Fatalf("release steps_json=%q, want atomic v1 snapshot",
			release.StepsJson)
	}
	vars, err := writerRepo.ListReleaseVariablesByRelease(ctx, release.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(vars) != 1 || vars[0].Value.String != "v1" {
		t.Fatalf("release variables=%+v, want atomic APP_VER=v1", vars)
	}
}

func TestRefreshReleaseSnapshotValidatesBeforeArtifactFetch(t *testing.T) {
	ctx := t.Context()
	repo := openHookedReleaseRepo(t, &releaseVarInsertHook{})

	var requests atomic.Int64
	server := testutil.PrivateHTTPSServer(t,
		http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			requests.Add(1)
			http.Error(w, "upstream failure", http.StatusBadGateway)
		}),
	)
	t.Cleanup(server.Close)
	repo.ArtifactClient = &artifact.Client{
		HTTP:    server.Client(),
		TempDir: t.TempDir(),
	}

	project, err := repo.Queries.CreateProject(
		ctx,
		db.CreateProjectParams{Name: "refresh-preflight"},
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
	release, err := handler.CreateReleaseSnapshot(
		ctx, repo, project.ID, "1.0.0",
	)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := repo.SaveProjectPackageRepository(
		ctx,
		project.ID,
		artifact.Repository{
			URLTemplate: server.URL + "/{version}.zip",
			AuthType:    "noauth",
		},
	); err != nil {
		t.Fatal(err)
	}
	tooManyRetries := repo.ResourceLimits().Execution.MaxRetries + 1
	if _, err := repo.DB.ExecContext(
		ctx,
		"UPDATE steps SET max_retries = ? WHERE id = ?",
		tooManyRetries,
		step.ID,
	); err != nil {
		t.Fatal(err)
	}

	_, err = handler.RefreshReleaseSnapshot(ctx, repo, release)
	if !errors.Is(err, agentexecution.ErrLimits) {
		t.Fatalf("RefreshReleaseSnapshot err=%v, want %v",
			err, agentexecution.ErrLimits)
	}
	if got := requests.Load(); got != 0 {
		t.Fatalf("upstream requests=%d, want 0", got)
	}
}

func TestRefreshReleaseSnapshotRejectsConcurrentRepositoryAttachment(
	t *testing.T,
) {
	ctx := t.Context()
	dsn := sqlitefixture.DSN(
		t,
		filepath.Join(t.TempDir(), "refresh-repo-race.db"),
		"_pragma=foreign_keys(1)&_pragma=journal_mode(WAL)&"+
			"_pragma=busy_timeout(5000)",
	)
	base, err := sql.Open("sqlite", dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = base.Close() })

	writerDB, err := sql.Open("sqlite", dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = writerDB.Close() })
	writerRepo := repository.New(writerDB)
	box, err := secret.NewBox(make([]byte, 32))
	if err != nil {
		t.Fatal(err)
	}
	writerRepo.SetSecretBox(box)

	payload := testArtifactZIP(t)
	server := testutil.PrivateHTTPSServer(t,
		http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			if _, err := w.Write(payload); err != nil {
				t.Error(err)
			}
		}),
	)
	t.Cleanup(server.Close)
	writerRepo.ArtifactClient = &artifact.Client{
		HTTP:    server.Client(),
		TempDir: t.TempDir(),
	}

	project, err := writerRepo.Queries.CreateProject(
		ctx,
		db.CreateProjectParams{Name: "refresh-repo-race"},
	)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := writerRepo.SaveProjectPackageRepository(
		ctx,
		project.ID,
		artifact.Repository{
			URLTemplate: server.URL + "/{version}.zip",
			AuthType:    "noauth",
		},
	); err != nil {
		t.Fatal(err)
	}
	step, err := writerRepo.CreateStepWithPlacement(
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
	release, err := handler.CreateReleaseSnapshot(
		ctx, writerRepo, project.ID, "1.0.0",
	)
	if err != nil {
		t.Fatal(err)
	}
	// Populate an existing pin, then detach the source so resolution sees nil.
	release, err = handler.RefreshReleaseSnapshot(ctx, writerRepo, release)
	if err != nil {
		t.Fatal(err)
	}
	oldPin, err := writerRepo.Queries.GetReleaseArtifact(ctx, release.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := writerRepo.RemoveProjectPackageRepository(
		ctx,
		project.ID,
	); err != nil {
		t.Fatal(err)
	}

	var (
		attachOnce sync.Once
		attachErr  error
	)
	spy := &snapshotTxSpy{
		onBeforeLockProject: func() {
			attachOnce.Do(func() {
				_, err := writerRepo.SaveProjectPackageRepository(
					ctx,
					project.ID,
					artifact.Repository{
						URLTemplate: server.URL + "/new-{version}.zip",
						AuthType:    "noauth",
					},
				)
				if err != nil {
					attachErr = err
					return
				}
				_, attachErr = writerRepo.Queries.UpdateStep(
					ctx,
					db.UpdateStepParams{
						ID:             step.ID,
						Name:           step.Name,
						ScriptBody:     "echo v2",
						SortOrder:      step.SortOrder,
						TimeoutSeconds: step.TimeoutSeconds,
						MaxRetries:     step.MaxRetries,
						Interpreter:    step.Interpreter,
						ContainerImage: step.ContainerImage,
						VariableNames:  step.VariableNames,
					},
				)
			})
		},
	}
	conn := sql.OpenDB(snapshotTxSpyConnector{
		upstream: base.Driver(),
		dsn:      dsn,
		spy:      spy,
	})
	t.Cleanup(func() { _ = conn.Close() })
	repo := repository.New(conn)
	repo.SetSecretBox(box)
	repo.ArtifactClient = writerRepo.ArtifactClient

	_, err = handler.RefreshReleaseSnapshot(ctx, repo, release)
	if attachErr != nil {
		t.Fatalf("concurrent attach err=%v", attachErr)
	}
	if !errors.Is(err, repository.ErrArtifactRepositoryPinned) {
		t.Fatalf("RefreshReleaseSnapshot err=%v, want %v",
			err, repository.ErrArtifactRepositoryPinned)
	}
	after, err := writerRepo.Queries.GetDeploymentRelease(ctx, release.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(after.StepsJson, "echo v1") ||
		strings.Contains(after.StepsJson, "echo v2") {
		t.Fatalf("steps_json=%q, want preserved echo v1", after.StepsJson)
	}
	pinAfter, err := writerRepo.Queries.GetReleaseArtifact(ctx, release.ID)
	if err != nil {
		t.Fatalf("old artifact pin lost: %v", err)
	}
	if pinAfter != oldPin {
		t.Fatalf("artifact pin changed: got %+v, want %+v", pinAfter, oldPin)
	}
}

func testArtifactZIP(t *testing.T) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	entry, err := zw.Create("app.txt")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := entry.Write([]byte("package")); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

type snapshotTxSpy struct {
	mu                  sync.Mutex
	nextTxID            int64
	stepsTxID           int64
	stepsIsolation      driver.IsolationLevel
	varsTxID            int64
	varsIsolation       driver.IsolationLevel
	onAfterListSteps    func()
	onBeforeLockProject func()
}

func (s *snapshotTxSpy) beginTx(iso driver.IsolationLevel) int64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.nextTxID++
	return s.nextTxID
}

func (s *snapshotTxSpy) recordQuery(
	query string,
	txID int64,
	iso driver.IsolationLevel,
) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.stepsTxID == 0 &&
		strings.Contains(query, "-- name: ListStepsByProject :many") {
		s.stepsTxID = txID
		s.stepsIsolation = iso
	}
	if s.varsTxID == 0 &&
		strings.Contains(query, "-- name: ListVariablesByProject :many") {
		s.varsTxID = txID
		s.varsIsolation = iso
	}
}

func (s *snapshotTxSpy) snapshotTxInfo() (
	int64, driver.IsolationLevel, int64, driver.IsolationLevel,
) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.stepsTxID, s.stepsIsolation, s.varsTxID, s.varsIsolation
}

type snapshotTxSpyConnector struct {
	upstream driver.Driver
	dsn      string
	spy      *snapshotTxSpy
}

func (c snapshotTxSpyConnector) Driver() driver.Driver { return c.upstream }

func (c snapshotTxSpyConnector) Connect(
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
	return &snapshotTxSpyConn{Conn: conn, spy: c.spy}, nil
}

type snapshotTxSpyConn struct {
	driver.Conn
	spy *snapshotTxSpy
	tx  *snapshotTxSpyTx
}

func (c *snapshotTxSpyConn) BeginTx(
	ctx context.Context,
	opts driver.TxOptions,
) (driver.Tx, error) {
	tx, err := c.Conn.(driver.ConnBeginTx).BeginTx(ctx, opts)
	if err != nil {
		return nil, err
	}
	wrapped := &snapshotTxSpyTx{
		Tx:        tx,
		conn:      c,
		id:        c.spy.beginTx(opts.Isolation),
		isolation: opts.Isolation,
	}
	c.tx = wrapped
	return wrapped, nil
}

func (c *snapshotTxSpyConn) CheckNamedValue(value *driver.NamedValue) error {
	if checker, ok := c.Conn.(driver.NamedValueChecker); ok {
		return checker.CheckNamedValue(value)
	}
	return driver.ErrSkip
}

func (c *snapshotTxSpyConn) ResetSession(ctx context.Context) error {
	if reset, ok := c.Conn.(driver.SessionResetter); ok {
		return reset.ResetSession(ctx)
	}
	return nil
}

func (c *snapshotTxSpyConn) ExecContext(
	ctx context.Context,
	query string,
	args []driver.NamedValue,
) (driver.Result, error) {
	if strings.Contains(query, "-- name: LockProject :execrows") &&
		c.spy.onBeforeLockProject != nil {
		c.spy.onBeforeLockProject()
	}
	return c.Conn.(driver.ExecerContext).ExecContext(ctx, query, args)
}

func (c *snapshotTxSpyConn) QueryContext(
	ctx context.Context,
	query string,
	args []driver.NamedValue,
) (driver.Rows, error) {
	var (
		txID int64
		iso  driver.IsolationLevel
	)
	if c.tx != nil {
		txID = c.tx.id
		iso = c.tx.isolation
	}
	c.spy.recordQuery(query, txID, iso)
	rows, err := c.Conn.(driver.QueryerContext).QueryContext(ctx, query, args)
	if err == nil &&
		strings.Contains(query, "-- name: ListStepsByProject :many") &&
		c.spy.onAfterListSteps != nil {
		c.spy.onAfterListSteps()
	}
	return rows, err
}

type snapshotTxSpyTx struct {
	driver.Tx
	conn      *snapshotTxSpyConn
	id        int64
	isolation driver.IsolationLevel
}

func (t *snapshotTxSpyTx) Commit() error {
	t.conn.tx = nil
	return t.Tx.Commit()
}

func (t *snapshotTxSpyTx) Rollback() error {
	t.conn.tx = nil
	return t.Tx.Rollback()
}
