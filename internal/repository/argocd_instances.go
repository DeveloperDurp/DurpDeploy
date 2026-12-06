package repository

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"unicode"

	"durpdeploy/internal/argocd"
	"durpdeploy/internal/db"
	"github.com/google/uuid"
)

var (
	ErrArgoInstanceAccess = errors.New(
		"ArgoCD access is not granted for this project and environment",
	)
	ErrArgoInstanceInUse = errors.New(
		"ArgoCD catalog entry is in use",
	)
	ErrArgoInstanceCredentialChanged = errors.New(
		"ArgoCD token changed during verification. Review the settings and try again",
	)
)

// Older servers read only the CA field. Give them an invalid PEM value for
// pinned instances so they cannot fall back to system trust during a rollout.
const pinnedInstanceCA = "ArgoCD leaf certificate pin required"

func argoInstanceCA(instance db.ArgocdInstance) string {
	if instance.CertificatePin != "" && instance.Ca == pinnedInstanceCA {
		return ""
	}
	return instance.Ca
}

type ArgoInstanceInput struct {
	Name             string `json:"name"`
	URL              string `json:"url"`
	CA               string `json:"ca"`
	TrustInvalidCert bool   `json:"trust_invalid_cert,omitempty"`
	Token            string `json:"token"`
}

type ArgoInstanceGrantInput struct {
	ProjectID     int64           `json:"project_id"`
	EnvironmentID int64           `json:"environment_id"`
	CredentialID  string          `json:"credential_id"`
	Application   argocd.Identity `json:"application"`
}

// ArgoNewTargetInput authorizes one target during a project configuration save.
type ArgoNewTargetInput struct {
	InstanceID   string          `json:"instance_id"`
	CredentialID string          `json:"credential_id"`
	Application  argocd.Identity `json:"application"`
	ProjectForm  bool            `json:"-"`
	EditKey      string          `json:"-"`
}

type ArgoInstanceGrant struct {
	ID              string          `json:"id"`
	InstanceID      string          `json:"instance_id"`
	InstanceName    string          `json:"instance_name"`
	CredentialID    string          `json:"credential_id"`
	CredentialName  string          `json:"credential_name"`
	ProjectID       int64           `json:"project_id"`
	ProjectName     string          `json:"project_name"`
	EnvironmentID   int64           `json:"environment_id"`
	EnvironmentName string          `json:"environment_name"`
	ClusterName     string          `json:"cluster_name,omitempty"`
	Application     argocd.Identity `json:"application"`
}

type argoGrantIdentity struct {
	argocd.Identity
	ClusterName string `json:"cluster_name,omitempty"`
}

// TargetInput projects saved grant metadata into the project editor.
func (g ArgoInstanceGrant) TargetInput() ArgoNewTargetInput {
	application := g.Application
	application.Destination.Name = g.ClusterName
	application.Destination.Server = ""
	return ArgoNewTargetInput{
		InstanceID: g.InstanceID, CredentialID: g.CredentialID,
		Application: application,
	}
}

func (g ArgoInstanceGrant) hasResolvedCluster() bool {
	return g.ClusterName != "" && g.Application.Destination.Name == "" &&
		g.Application.Destination.Server != ""
}

type ArgoInstanceDetail struct {
	db.ArgocdInstance
	Credentials []db.ArgocdInstanceCredential `json:"credentials"`
	Grants      []ArgoInstanceGrant           `json:"grants"`
}

func (r *Repository) ArgoInstances(
	ctx context.Context,
) ([]db.ArgocdInstance, error) {
	rows, err := r.Queries.ListArgoInstances(ctx)
	if err == nil && rows == nil {
		rows = []db.ArgocdInstance{}
	}
	for i := range rows {
		rows[i].Ca = argoInstanceCA(rows[i])
	}
	return rows, err
}

func (r *Repository) ArgoInstance(
	ctx context.Context, id string,
) (ArgoInstanceDetail, error) {
	instance, err := r.Queries.GetArgoInstance(ctx, id)
	if err != nil {
		return ArgoInstanceDetail{}, err
	}
	instance.Ca = argoInstanceCA(instance)
	credentials, err := r.Queries.ListArgoInstanceCredentials(ctx, id)
	if err != nil {
		return ArgoInstanceDetail{}, err
	}
	for i := range credentials {
		credentials[i].TokenCiphertext = ""
	}
	if credentials == nil {
		credentials = []db.ArgocdInstanceCredential{}
	}
	rows, err := r.Queries.ListArgoInstanceGrants(ctx, id)
	if err != nil {
		return ArgoInstanceDetail{}, err
	}
	grants := make([]ArgoInstanceGrant, 0, len(rows))
	for _, row := range rows {
		grant, err := argoInstanceGrant(db.GetArgoInstanceGrantRow(row))
		if err != nil {
			return ArgoInstanceDetail{}, err
		}
		grants = append(grants, grant)
	}
	return ArgoInstanceDetail{instance, credentials, grants}, nil
}

func (r *Repository) CreateArgoInstance(
	ctx context.Context, input ArgoInstanceInput,
) (db.ArgocdInstance, error) {
	name := strings.TrimSpace(input.Name)
	if !validArgoInstanceName(name) {
		return db.ArgocdInstance{}, &argocd.FieldError{
			Field: "name", Message: "Enter an instance name of 128 characters or fewer.",
		}
	}
	ciphertext, err := r.encryptArgoInstanceToken(input.Token)
	if err != nil {
		return db.ArgocdInstance{}, err
	}
	endpoint := strings.TrimRight(strings.TrimSpace(input.URL), "/")
	config := argoInstanceValidationConfig()
	config.URL, config.CA = endpoint, input.CA
	pin, err := argocd.ProbeCertificate(ctx, config, input.TrustInvalidCert)
	if errors.Is(err, argocd.ErrInvalid) && config.CA == "" {
		err = &argocd.FieldError{
			Field: "url", Message: "Enter a valid HTTPS URL, such as https://argocd.example.com.",
		}
	}
	if err != nil {
		return db.ArgocdInstance{}, err
	}
	instance := db.ArgocdInstance{
		ID: uuid.NewString(), Name: name, Endpoint: endpoint, Ca: input.CA,
		CertificatePin: pin,
	}
	if err := verifyArgoInstanceToken(ctx, instance, input.Token); err != nil {
		return db.ArgocdInstance{}, err
	}
	params := db.CreateArgoInstanceParams(instance)
	if pin != "" {
		params.Ca = pinnedInstanceCA
	}
	err = r.WithCreationTx(ctx, func(q *db.Queries) error {
		if err := q.CreateArgoInstance(ctx, params); err != nil {
			return err
		}
		_, err := insertArgoInstanceCredential(
			ctx, q, instance.ID, "Default", ciphertext,
		)
		return err
	})
	return instance, err
}

func (r *Repository) RenameArgoInstance(
	ctx context.Context, id, name string,
) error {
	name = strings.TrimSpace(name)
	if !validArgoInstanceName(name) {
		return &argocd.FieldError{
			Field: "name", Message: "Enter an instance name of 128 characters or fewer.",
		}
	}
	return argoInstanceMutation(r.Queries.RenameArgoInstance(
		ctx, db.RenameArgoInstanceParams{ID: id, Name: name},
	))
}

func (r *Repository) DeleteArgoInstance(ctx context.Context, id string) error {
	return r.WithCreationTx(ctx, func(q *db.Queries) error {
		bindings, err := q.CountArgoInstanceBindings(ctx, id)
		if err != nil {
			return err
		}
		if bindings != 0 {
			return ErrArgoInstanceInUse
		}
		if err := q.DeleteOrphanArgoInstanceBindings(ctx, id); err != nil {
			return err
		}
		// The foreign key also guards against a concurrent bind after this check.
		if err := q.DeleteArgoInstanceGrants(ctx, id); err != nil {
			return argoInstanceMutation(0, err)
		}
		if err := q.DeleteArgoInstanceCredentials(ctx, id); err != nil {
			return argoInstanceMutation(0, err)
		}
		return argoInstanceMutation(q.DeleteArgoInstance(ctx, id))
	})
}

func insertArgoInstanceCredential(
	ctx context.Context, q *db.Queries, instanceID, name, ciphertext string,
) (db.ArgocdInstanceCredential, error) {
	credential := db.ArgocdInstanceCredential{
		ID: uuid.NewString(), InstanceID: instanceID, Name: name,
	}
	insert := db.CreateArgoInstanceCredentialParams(credential)
	insert.TokenCiphertext = ciphertext
	return credential, q.CreateArgoInstanceCredential(ctx, insert)
}

func (r *Repository) RotateArgoInstanceCredential(
	ctx context.Context, instanceID, credentialID, token string,
) error {
	ciphertext, err := r.encryptArgoInstanceToken(token)
	if err != nil {
		return err
	}
	credential, err := r.Queries.GetArgoInstanceCredential(ctx, credentialID)
	if err != nil {
		return err
	}
	if credential.InstanceID != instanceID {
		return sql.ErrNoRows
	}
	instance, err := r.Queries.GetArgoInstance(ctx, instanceID)
	if err != nil {
		return err
	}
	if err := verifyArgoInstanceToken(ctx, instance, token); err != nil {
		return err
	}
	return r.WithCreationTx(ctx, func(q *db.Queries) error {
		locked, err := q.LockArgoInstanceGrantCredential(
			ctx,
			db.LockArgoInstanceGrantCredentialParams{
				ID: credential.ID, InstanceID: instanceID,
				TokenCiphertext: credential.TokenCiphertext,
			},
		)
		if err != nil {
			return err
		}
		if locked != 1 {
			return ErrArgoInstanceCredentialChanged
		}
		return argoInstanceMutation(q.UpdateArgoInstanceCredentialToken(
			ctx, db.UpdateArgoInstanceCredentialTokenParams{
				InstanceID: instanceID, ID: credentialID, TokenCiphertext: ciphertext,
			},
		))
	})
}

func (r *Repository) CreateArgoInstanceGrant(
	ctx context.Context, instanceID string, input ArgoInstanceGrantInput,
) (ArgoInstanceGrant, error) {
	draft, err := r.prepareArgoInstanceGrant(ctx, instanceID, input)
	if err != nil {
		return ArgoInstanceGrant{}, err
	}
	var grant ArgoInstanceGrant
	err = r.WithCreationTx(ctx, func(q *db.Queries) error {
		if err := lockArgoTargetScope(ctx, q, input.ProjectID, input.EnvironmentID); err != nil {
			return err
		}
		if err := draft.create(ctx, q); err != nil {
			return err
		}
		row, err := q.GetArgoInstanceGrant(ctx, draft.grant.ID)
		if err != nil {
			return err
		}
		grant, err = argoInstanceGrant(row)
		return err
	})
	if isForeignKeyViolation(err) || errors.Is(err, ErrArgoEnvironment) {
		return ArgoInstanceGrant{}, sql.ErrNoRows
	}
	return grant, err
}

type argoPreparedGrant struct {
	grant             ArgoInstanceGrant
	checkedCiphertext string
}

func (r *Repository) prepareArgoInstanceGrant(
	ctx context.Context, instanceID string, input ArgoInstanceGrantInput,
) (argoPreparedGrant, error) {
	if input.Application.Namespace == "" {
		input.Application.Namespace = argocd.DefaultApplicationNamespace
	}
	input.Application.Destination.Name = strings.TrimSpace(
		input.Application.Destination.Name,
	)
	if input.ProjectID <= 0 {
		return argoPreparedGrant{}, &argocd.FieldError{
			Field: "project_id", Message: "Select a DurpDeploy project.",
		}
	}
	if input.EnvironmentID <= 0 {
		return argoPreparedGrant{}, &argocd.FieldError{
			Field: "environment_id", Message: "Select a DurpDeploy environment.",
		}
	}
	if err := input.Application.ValidateGrant(); err != nil {
		return argoPreparedGrant{}, err
	}
	var clusterName, checkedCiphertext string
	destination := &input.Application.Destination
	if destination.Name != "" && destination.Server == "" {
		server, ciphertext, err := r.resolveArgoGrantCluster(
			ctx,
			instanceID,
			input,
		)
		if err != nil {
			return argoPreparedGrant{}, err
		}
		clusterName = destination.Name
		checkedCiphertext = ciphertext
		destination.Server, destination.Name = server, ""
	}
	return argoPreparedGrant{
		grant: ArgoInstanceGrant{
			ID: uuid.NewString(), InstanceID: instanceID,
			CredentialID: input.CredentialID, ProjectID: input.ProjectID,
			EnvironmentID: input.EnvironmentID, Application: input.Application,
			ClusterName: clusterName,
		},
		checkedCiphertext: checkedCiphertext,
	}, nil
}

// create acquires the credential lock after the environment and project locks.
func (draft *argoPreparedGrant) create(
	ctx context.Context,
	q *db.Queries,
) error {
	if draft == nil {
		return nil
	}
	grant := draft.grant
	credential, err := q.GetArgoInstanceCredential(ctx, grant.CredentialID)
	if err != nil {
		return err
	}
	if credential.InstanceID != grant.InstanceID {
		return ErrArgoInstanceAccess
	}
	if draft.checkedCiphertext != "" {
		locked, err := q.LockArgoInstanceGrantCredential(
			ctx, db.LockArgoInstanceGrantCredentialParams{
				ID: credential.ID, InstanceID: grant.InstanceID,
				TokenCiphertext: draft.checkedCiphertext,
			},
		)
		if err != nil {
			return err
		}
		if locked != 1 {
			return ErrArgoInstanceCredentialChanged
		}
	}
	return insertArgoInstanceGrant(ctx, q, grant)
}

func (r *Repository) resolveArgoGrantCluster(
	ctx context.Context, instanceID string, input ArgoInstanceGrantInput,
) (string, string, error) {
	client, ciphertext, err := r.argoInstanceClusterClient(
		ctx,
		instanceID,
		input.CredentialID,
	)
	if err != nil {
		return "", "", err
	}
	defer client.Close()
	server, err := client.ClusterServer(ctx, input.Application.Destination.Name)
	return server, ciphertext, err
}

func (r *Repository) ArgoInstanceClusterNames(
	ctx context.Context, instanceID, credentialID string,
) ([]string, error) {
	client, _, err := r.argoInstanceClusterClient(ctx, instanceID, credentialID)
	if err != nil {
		return nil, err
	}
	defer client.Close()
	return client.ClusterNames(ctx)
}

func (r *Repository) argoInstanceClusterClient(
	ctx context.Context, instanceID, credentialID string,
) (*argocd.Client, string, error) {
	if credentialID == "" {
		return nil, "", argocd.ErrInvalid
	}
	credential, err := r.Queries.GetArgoInstanceCredential(ctx, credentialID)
	if err != nil {
		return nil, "", err
	}
	if credential.InstanceID != instanceID {
		return nil, "", ErrArgoInstanceAccess
	}
	config, err := r.argoInstanceCredentialConfig(ctx, r.Queries, credential)
	if err != nil {
		return nil, "", err
	}
	client, err := argocd.NewClient(config)
	return client, credential.TokenCiphertext, err
}

func insertArgoInstanceGrant(
	ctx context.Context, q *db.Queries, grant ArgoInstanceGrant,
) error {
	identity, err := json.Marshal(argoGrantIdentity{
		Identity: grant.Application, ClusterName: grant.ClusterName,
	})
	if err != nil {
		return err
	}
	return q.CreateArgoInstanceGrant(ctx, db.CreateArgoInstanceGrantParams{
		ID: grant.ID, CredentialID: grant.CredentialID, ProjectID: grant.ProjectID,
		EnvironmentID: grant.EnvironmentID, IdentityJson: string(identity),
	})
}

func (r *Repository) DeleteArgoInstanceGrant(
	ctx context.Context, instanceID, grantID string,
) error {
	return r.WithCreationTx(ctx, func(q *db.Queries) error {
		row, err := q.GetArgoInstanceGrant(ctx, grantID)
		if err != nil {
			return err
		}
		if row.InstanceID != instanceID {
			return sql.ErrNoRows
		}
		if err := q.DeleteOrphanArgoGrantBinding(ctx, grantID); err != nil {
			return err
		}
		binding, err := q.GetArgoInstanceBinding(
			ctx,
			db.GetArgoInstanceBindingParams{
				ProjectID: row.ProjectID, EnvironmentID: row.EnvironmentID,
			},
		)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		if binding.GrantID == grantID {
			return ErrArgoInstanceInUse
		}
		return argoInstanceMutation(q.DeleteArgoInstanceGrant(ctx, grantID))
	})
}

func (r *Repository) ProjectArgoInstanceGrants(
	ctx context.Context, projectID int64,
) ([]ArgoInstanceGrant, error) {
	rows, err := r.Queries.ListProjectArgoInstanceGrants(ctx, projectID)
	if err != nil {
		return nil, err
	}
	grants := make([]ArgoInstanceGrant, 0, len(rows))
	for _, row := range rows {
		grant, err := argoInstanceGrant(db.GetArgoInstanceGrantRow(row))
		if err != nil {
			return nil, err
		}
		grants = append(grants, grant)
	}
	return grants, nil
}

func argoInstanceGrant(
	row db.GetArgoInstanceGrantRow,
) (ArgoInstanceGrant, error) {
	grant := ArgoInstanceGrant{
		ID: row.ID, InstanceID: row.InstanceID, InstanceName: row.InstanceName,
		CredentialID: row.CredentialID, ProjectID: row.ProjectID,
		CredentialName: row.CredentialName,
		ProjectName:    row.ProjectName, EnvironmentID: row.EnvironmentID,
		EnvironmentName: row.EnvironmentName,
	}
	var identity argoGrantIdentity
	if err := json.Unmarshal([]byte(row.IdentityJson), &identity); err != nil {
		return ArgoInstanceGrant{}, argocd.ErrInvalid
	}
	grant.Application = identity.Identity
	grant.ClusterName = identity.ClusterName
	if grant.ClusterName == "" {
		grant.ClusterName = grant.Application.Destination.Name
	}
	return grant, nil
}

func (r *Repository) argoInstanceGrantConfig(
	ctx context.Context, q *db.Queries, projectID, environmentID int64,
	grantID string,
) (ArgoInstanceGrant, argocd.Config, error) {
	row, err := q.GetArgoInstanceGrant(ctx, grantID)
	if errors.Is(err, sql.ErrNoRows) {
		return ArgoInstanceGrant{}, argocd.Config{}, ErrArgoInstanceAccess
	}
	if err != nil {
		return ArgoInstanceGrant{}, argocd.Config{}, err
	}
	if row.ProjectID != projectID || row.EnvironmentID != environmentID {
		return ArgoInstanceGrant{}, argocd.Config{}, ErrArgoInstanceAccess
	}
	grant, err := argoInstanceGrant(row)
	if err != nil {
		return ArgoInstanceGrant{}, argocd.Config{}, err
	}
	credential, err := q.GetArgoInstanceCredential(ctx, grant.CredentialID)
	if err != nil {
		return ArgoInstanceGrant{}, argocd.Config{}, err
	}
	config, err := r.argoConfigForGrant(ctx, q, grant, credential)
	return grant, config, err
}

func (r *Repository) argoConfigForGrant(
	ctx context.Context, q *db.Queries, grant ArgoInstanceGrant,
	credential db.ArgocdInstanceCredential,
) (argocd.Config, error) {
	config, err := r.argoInstanceCredentialConfig(ctx, q, credential)
	if err != nil {
		return argocd.Config{}, err
	}
	config.Project = grant.Application.Project
	config.AppNamespace = grant.Application.Namespace
	config.Application = grant.Application.Name
	if grant.hasResolvedCluster() {
		config = config.WithNamedCluster(
			grant.ClusterName, grant.Application.Destination.Server,
		)
	}
	return config, config.Validate()
}

func (r *Repository) argoInstanceCredentialConfig(
	ctx context.Context, q *db.Queries,
	credential db.ArgocdInstanceCredential,
) (argocd.Config, error) {
	instance, err := q.GetArgoInstance(ctx, credential.InstanceID)
	if err != nil {
		return argocd.Config{}, err
	}
	if r.secrets == nil {
		return argocd.Config{}, errArgoInstanceEncryption
	}
	token, err := r.secrets.Decrypt(credential.TokenCiphertext)
	if err != nil {
		return argocd.Config{}, err
	}
	return argoInstanceConfig(instance, token), nil
}

func argoInstanceConfig(
	instance db.ArgocdInstance,
	token string,
) argocd.Config {
	return argocd.Config{
		URL: instance.Endpoint, CA: argoInstanceCA(instance), Token: token,
		Project: "default", AppNamespace: "argocd",
		CertificatePin: instance.CertificatePin,
	}
}

func verifyArgoInstanceToken(
	ctx context.Context, instance db.ArgocdInstance, token string,
) error {
	client, err := argocd.NewClient(argoInstanceConfig(instance, token))
	if err != nil {
		return err
	}
	defer client.Close()
	err = client.CheckAuthentication(ctx)
	if errors.Is(err, argocd.ErrAuthentication) {
		return &argocd.FieldError{Field: "token", Message: err.Error()}
	}
	return err
}

func validArgoInstanceName(name string) bool {
	return name != "" && len(name) <= 128 &&
		strings.IndexFunc(name, unicode.IsControl) == -1
}

func argoInstanceValidationConfig() argocd.Config {
	return argocd.Config{
		URL: "https://argocd.example", Project: "validation",
		AppNamespace: "validation", Token: "validation",
	}
}

var errArgoInstanceEncryption = errors.New(
	"ArgoCD credentials require secret encryption",
)

func (r *Repository) encryptArgoInstanceToken(token string) (string, error) {
	config := argoInstanceValidationConfig()
	config.Token = token
	if err := config.Validate(); err != nil {
		return "", &argocd.FieldError{
			Field: "token", Message: "Paste the ArgoCD API token without spaces.",
		}
	}
	if r.secrets == nil {
		return "", errArgoInstanceEncryption
	}
	return r.secrets.Encrypt(token)
}

func argoInstanceMutation(count int64, err error) error {
	if isForeignKeyViolation(err) {
		return ErrArgoInstanceInUse
	}
	if err != nil {
		return err
	}
	if count == 0 {
		return sql.ErrNoRows
	}
	return nil
}

// MigrateArgoInstances imports unbound targets before server startup.
// The target identity, revision, and operation snapshots stay intact.
func (r *Repository) MigrateArgoInstances(ctx context.Context) error {
	return r.WithCreationTx(ctx, func(q *db.Queries) error {
		claimed, err := q.ClaimArgoInstanceMigration(ctx)
		if err != nil || claimed == 0 {
			return err
		}
		rows, err := q.ListUnboundArgoConnections(ctx)
		if err != nil {
			return err
		}
		instances := make(map[argoInstanceTrust]string)
		for _, row := range rows {
			if err := r.migrateArgoInstanceTarget(ctx, q, row, instances); err != nil {
				return fmt.Errorf(
					"project %d environment %d: %w",
					row.ProjectID,
					row.EnvironmentID,
					err,
				)
			}
		}
		return nil
	})
}

type argoInstanceTrust struct{ endpoint, ca string }

func (r *Repository) migrateArgoInstanceTarget(
	ctx context.Context, q *db.Queries, row db.ArgocdConnection,
	instances map[argoInstanceTrust]string,
) error {
	// Lock projects in the order of ListUnboundArgoConnections. Recheck after
	// locking in case another server imported this target during startup.
	if count, err := q.LockProject(ctx, row.ProjectID); count == 0 ||
		err != nil {
		return err
	}
	key := db.GetArgoInstanceBindingParams{
		ProjectID: row.ProjectID, EnvironmentID: row.EnvironmentID,
	}
	if _, err := q.GetArgoInstanceBinding(ctx, key); !errors.Is(
		err,
		sql.ErrNoRows,
	) {
		return err
	}
	row, err := q.GetArgoConnectionForEnvironment(ctx, argoTargetKey(key))
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	config, err := r.decryptArgoConfig(row.ConfigCiphertext)
	if err != nil {
		return err
	}
	identity, err := argoIdentity(row)
	if err != nil {
		return err
	}
	if config.Application != identity.Name ||
		config.Project != identity.Project ||
		config.AppNamespace != identity.Namespace {
		return argocd.ErrChanged
	}
	identity.UID = ""
	// Legacy saves normalized the endpoint before encrypting it. Preserve the
	// stored spelling and CA so in-flight operation keys still match exactly.
	trust := argoInstanceTrust{config.URL, config.CA}
	instanceID := instances[trust]
	if instanceID == "" {
		instanceID = uuid.NewString()
		if err := q.CreateArgoInstance(ctx, db.CreateArgoInstanceParams{
			ID: instanceID, Name: "Migrated ArgoCD " + instanceID,
			Endpoint: trust.endpoint, Ca: trust.ca,
		}); err != nil {
			return err
		}
		instances[trust] = instanceID
	}
	ciphertext, err := r.encryptArgoInstanceToken(config.Token)
	if err != nil {
		return err
	}
	credential, err := insertArgoInstanceCredential(
		ctx, q, instanceID,
		fmt.Sprintf("Migrated target %d/%d", row.ProjectID, row.EnvironmentID),
		ciphertext,
	)
	if err != nil {
		return err
	}
	grantID := uuid.NewString()
	if err := insertArgoInstanceGrant(ctx, q, ArgoInstanceGrant{
		ID:        grantID,
		ProjectID: row.ProjectID, EnvironmentID: row.EnvironmentID,
		CredentialID: credential.ID, Application: identity,
	}); err != nil {
		return err
	}
	if err := q.CreateArgoInstanceBinding(ctx, db.CreateArgoInstanceBindingParams{
		ProjectID: row.ProjectID, EnvironmentID: row.EnvironmentID, GrantID: grantID,
	}); err != nil {
		return err
	}
	// Keep an opaque incarnation marker for package planning. The target's
	// credentials now live only in the catalog.
	marker, err := r.encryptArgoConfig(argocd.Config{})
	if err != nil {
		return err
	}
	return q.UpdateArgoConnectionRotationValue(
		ctx, db.UpdateArgoConnectionRotationValueParams{
			ProjectID: row.ProjectID, EnvironmentID: row.EnvironmentID,
			ConfigCiphertext: marker,
		},
	)
}
