package repository

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"sync"

	"durpdeploy/internal/argocd"
	"durpdeploy/internal/artifact"
	"durpdeploy/internal/config"
	"durpdeploy/internal/db"
	"durpdeploy/internal/secret"
)

type Repository struct {
	DB               *sql.DB
	Queries          *db.Queries
	secrets          *secret.Box
	remoteSignals    *remoteNotifications
	queueReady       chan struct{}
	rolloutReady     chan struct{}
	ArtifactClient   *artifact.Client
	stagingTransfers *stagingTransferState
	lifecycleMetrics *deploymentLifecycleObserver
	startup          *config.Config
}

// Repository views share notifications with the repository that owns the DB.
// Keep their synchronization state on a pointer so views can be copied safely.
type remoteNotifications struct {
	mu       sync.Mutex
	work     map[string]map[chan struct{}]struct{}
	stepDone sync.Map // deployment ID to buffered wake channel
}

// NewConfigured retains one immutable startup snapshot. Do not log or expose
// the snapshot: it can contain credentials for startup-only consumers.
func NewConfigured(dbConn *sql.DB, settings config.Config) *Repository {
	r := New(dbConn)
	r.startup = &settings
	r.ArtifactClient = artifact.NewClientWithLimits(settings.Limits.Artifact)
	return r
}

// StartupLookup keeps legacy test constructors compatible with their explicit
// process environment. Configured production repositories use only the snapshot.
func (r *Repository) StartupLookup(key string) (string, bool) {
	if r == nil || r.startup == nil {
		return os.LookupEnv(key)
	}
	return r.startup.LookupEnv(key)
}

func (r *Repository) ResourceLimits() config.Limits {
	if r == nil || r.startup == nil {
		return config.Defaults().Limits
	}
	return r.startup.Limits
}

func New(dbConn *sql.DB) *Repository {
	return &Repository{
		DB:           dbConn,
		Queries:      db.New(dbConn),
		queueReady:   make(chan struct{}, 1),
		rolloutReady: make(chan struct{}, 1),
		remoteSignals: &remoteNotifications{
			work: make(map[string]map[chan struct{}]struct{}),
		},
		ArtifactClient:   artifact.NewClient(),
		lifecycleMetrics: &deploymentLifecycleObserver{},
		stagingTransfers: &stagingTransferState{},
	}
}

// QueueReady wakes the local runner when admission promotes waiting work.
func (r *Repository) QueueReady() <-chan struct{} { return r.queueReady }

// RolloutReady wakes the rollout coordinator when deployment or rollout state changes.
func (r *Repository) RolloutReady() <-chan struct{} { return r.rolloutReady }

// NotifyRollout signals the rollout coordinator that durable state may be ready to advance.
func (r *Repository) NotifyRollout() {
	if r == nil || r.rolloutReady == nil {
		return
	}
	select {
	case r.rolloutReady <- struct{}{}:
	default:
	}
}

func (r *Repository) WatchRemoteWork(agentID string) (<-chan struct{}, func()) {
	notifications := r.remoteSignals
	wake := make(chan struct{}, 1)
	notifications.mu.Lock()
	if notifications.work[agentID] == nil {
		notifications.work[agentID] = make(map[chan struct{}]struct{})
	}
	notifications.work[agentID][wake] = struct{}{}
	notifications.mu.Unlock()
	return wake, func() {
		notifications.mu.Lock()
		defer notifications.mu.Unlock()
		watchers := notifications.work[agentID]
		delete(watchers, wake)
		if len(watchers) == 0 {
			delete(notifications.work, agentID)
		}
	}
}

func (r *Repository) notifyRemoteWork(agentID string) {
	notifications := r.remoteSignals
	notifications.mu.Lock()
	defer notifications.mu.Unlock()
	for wake := range notifications.work[agentID] {
		select {
		case wake <- struct{}{}:
		default:
		}
	}
}

// SetSecretBox configures the AES-GCM box used to encrypt/decrypt the
// `value` column of variables/release_variables (P1-3). Until this is
// called, values are stored/read as plaintext — production startup
// (cmd/server/main.go) refuses to boot without one; tests that don't
// exercise the encryption path may simply skip calling it.
func (r *Repository) SetSecretBox(box *secret.Box) {
	r.secrets = box
}

func (r *Repository) encryptValue(v sql.NullString) (sql.NullString, error) {
	if r.secrets == nil {
		return v, nil
	}
	return r.secrets.EncryptNullString(v)
}

func (r *Repository) decryptValue(v sql.NullString) (sql.NullString, error) {
	if r.secrets == nil {
		return v, nil
	}
	return r.secrets.DecryptNullString(v)
}

// EncryptValue exposes the encrypt step for callers that write
// variables/release_variables through a transaction-bound *db.Queries
// (e.g. release snapshot creation) instead of the wrapper methods below.
func (r *Repository) EncryptValue(v sql.NullString) (sql.NullString, error) {
	return r.encryptValue(v)
}

func (r *Repository) decryptVariable(v db.Variable) (db.Variable, error) {
	dv, err := r.decryptValue(v.Value)
	if err != nil {
		return db.Variable{}, fmt.Errorf("decrypt variable %d: %w", v.ID, err)
	}
	v.Value = dv
	return v, nil
}

func (r *Repository) decryptReleaseVariable(
	v db.ReleaseVariable,
) (db.ReleaseVariable, error) {
	dv, err := r.decryptValue(v.Value)
	if err != nil {
		return db.ReleaseVariable{}, fmt.Errorf(
			"decrypt release variable %d: %w", v.ID, err,
		)
	}
	v.Value = dv
	return v, nil
}

// CreateVariable encrypts arg.Value before insert and decrypts the row
// returned by the DB, so callers only ever see plaintext.
func (r *Repository) CreateVariable(
	ctx context.Context,
	arg db.CreateVariableParams,
) (db.Variable, error) {
	if err := validateProjectVariableName(arg.Name, arg.Secret != 0 || arg.IsCredential != 0); err != nil {
		return db.Variable{}, err
	}
	enc, err := r.encryptValue(arg.Value)
	if err != nil {
		return db.Variable{}, fmt.Errorf("encrypt variable value: %w", err)
	}
	arg.Value = enc
	v, err := r.Queries.CreateVariable(ctx, arg)
	if err != nil {
		if isForeignKeyViolation(err) {
			return db.Variable{}, ErrVariableParent
		}
		return db.Variable{}, err
	}
	return r.decryptVariable(v)
}

func validateProjectVariableName(name string, secret bool) error {
	if argocd.HelmValueVariablePath(name) != "" {
		if secret {
			return fmt.Errorf(
				"%w: Helm paths require non-secret variables",
				argocd.ErrHelmValueMapping,
			)
		}
		return nil
	}
	if err := validateVariableName(name); err != nil {
		return err
	}
	return rejectReservedArtifactVariable(name)
}

// UpdateVariable encrypts arg.Value before update and decrypts the
// returned row.
func (r *Repository) UpdateVariable(
	ctx context.Context,
	arg db.UpdateVariableParams,
) (db.Variable, error) {
	if err := validateProjectVariableName(arg.Name, arg.Secret != 0); err != nil {
		return db.Variable{}, err
	}
	enc, err := r.encryptValue(arg.Value)
	if err != nil {
		return db.Variable{}, fmt.Errorf("encrypt variable value: %w", err)
	}
	arg.Value = enc
	v, err := r.Queries.UpdateVariable(ctx, arg)
	if err != nil {
		if isForeignKeyViolation(err) {
			return db.Variable{}, ErrVariableParent
		}
		return db.Variable{}, err
	}
	return r.decryptVariable(v)
}

// UpdateVariableKeepValue updates a variable's metadata without
// touching the stored value column, so a blank-secret preserve
// update can never revert a concurrent secret rotation.
// The update and decrypt are wrapped in a transaction so a
// decrypt failure rolls back the committed metadata change.
func (r *Repository) UpdateVariableKeepValue(
	ctx context.Context,
	arg db.UpdateVariableKeepValueParams,
) (db.Variable, error) {
	if err := validateProjectVariableName(arg.Name, arg.Secret != 0); err != nil {
		return db.Variable{}, err
	}
	var v db.Variable
	if err := r.WithTx(ctx, func(q *db.Queries) error {
		var err error
		v, err = q.UpdateVariableKeepValue(ctx, arg)
		if err != nil {
			if isForeignKeyViolation(err) {
				return ErrVariableParent
			}
			return err
		}
		v, err = r.decryptVariable(v)
		return err
	}); err != nil {
		return db.Variable{}, err
	}
	return v, nil
}

// GetVariable returns the variable with its value decrypted.
func (r *Repository) GetVariable(
	ctx context.Context,
	id int64,
) (db.Variable, error) {
	v, err := r.Queries.GetVariable(ctx, id)
	if err != nil {
		return db.Variable{}, err
	}
	return r.decryptVariable(v)
}

// ListVariablesByProject returns variables with their values decrypted.
func (r *Repository) ListVariablesByProject(
	ctx context.Context,
	projectID int64,
) ([]db.Variable, error) {
	vars, err := r.Queries.ListVariablesByProject(ctx, projectID)
	if err != nil {
		return nil, err
	}
	for i := range vars {
		dv, err := r.decryptVariable(vars[i])
		if err != nil {
			return nil, err
		}
		vars[i] = dv
	}
	return vars, nil
}

// ListVariablesByProjectPaginated returns filtered, paginated
// variables with their values decrypted.
func (r *Repository) ListVariablesByProjectPaginated(
	ctx context.Context,
	arg db.ListVariablesByProjectPaginatedParams,
) ([]db.Variable, error) {
	vars, err := r.Queries.ListVariablesByProjectPaginated(ctx, arg)
	if err != nil {
		return nil, err
	}
	for i := range vars {
		dv, err := r.decryptVariable(vars[i])
		if err != nil {
			return nil, err
		}
		vars[i] = dv
	}
	return vars, nil
}

// GetReleaseVariable returns a release variable with its value decrypted.
func (r *Repository) GetReleaseVariable(
	ctx context.Context,
	id int64,
) (db.ReleaseVariable, error) {
	v, err := r.Queries.GetReleaseVariable(ctx, id)
	if err != nil {
		return db.ReleaseVariable{}, err
	}
	return r.decryptReleaseVariable(v)
}

// ListReleaseVariablesByRelease returns release variables with their
// values decrypted. The runner relies on these plaintext values for
// env injection and log redaction.
func (r *Repository) ListReleaseVariablesByRelease(
	ctx context.Context,
	releaseID int64,
) ([]db.ReleaseVariable, error) {
	vars, err := r.Queries.ListReleaseVariablesByRelease(ctx, releaseID)
	if err != nil {
		return nil, err
	}
	for i := range vars {
		dv, err := r.decryptReleaseVariable(vars[i])
		if err != nil {
			return nil, err
		}
		vars[i] = dv
	}
	return vars, nil
}

// WithTx runs fn inside a DB transaction, passing it a *db.Queries bound to
// that transaction. The transaction is committed if fn returns nil, and
// rolled back otherwise.
func (r *Repository) WithTx(
	ctx context.Context,
	fn func(q *db.Queries) error,
) error {
	tx, err := r.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	if err := fn(r.Queries.WithTx(tx)); err != nil {
		return errors.Join(err, tx.Rollback())
	}
	return tx.Commit()
}
