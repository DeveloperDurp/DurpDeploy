package repository

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/url"
	"strings"
	"time"

	"durpdeploy/internal/argocd"
	"durpdeploy/internal/db"
	"github.com/google/uuid"
)

// swagger:model ArgoPackageInput
type ArgoPackageInput struct {
	argocd.Config
	Revision            int64               `json:"revision"`
	EnvironmentID       int64               `json:"environment_id"`
	GrantID             string              `json:"instance_target_id,omitempty"`
	NewTarget           *ArgoNewTargetInput `json:"new_target,omitempty"`
	ManifestPath        string              `json:"manifest_path"`
	Destination         argocd.Destination  `json:"destination"`
	ExpectedSettingsKey string              `json:"-"`
}

// swagger:model ArgoPackageSettings
type ArgoPackageSettings struct {
	Connection   ArgoConnection `json:"connection"`
	ManifestPath string         `json:"manifest_path"`
	SourceURL    string         `json:"source_url"`
	SettingsKey  string         `json:"-"`
	sourceKey    string
}

var ErrArgoSource = errors.New(
	"package deployment requires a stable HTTPS DURPDEPLOY_URL reachable and trusted by ArgoCD",
)

var ErrArgoManaged = errors.New(
	"application is not the expected DurpDeploy-managed Application; check its name, ownership, destination, and source",
)

func (r *Repository) ArgoPackageSettings(
	ctx context.Context,
	projectID int64,
	environmentID ...int64,
) (ArgoPackageSettings, error) {
	return r.argoPackageSettings(ctx, r.Queries, projectID, environmentID...)
}

func (r *Repository) argoPackageSettings(
	ctx context.Context, q *db.Queries, projectID int64, environmentID ...int64,
) (ArgoPackageSettings, error) {
	var result ArgoPackageSettings
	connection, err := r.argoConnection(ctx, q, projectID, environmentID...)
	if err != nil {
		return result, err
	}
	target := argoTargetKey{
		ProjectID:     projectID,
		EnvironmentID: connection.EnvironmentID,
	}
	settings, err := q.GetArgoPackageConfig(
		ctx,
		db.GetArgoPackageConfigParams(target),
	)
	if err != nil {
		return result, err
	}
	source, err := q.GetArgoPackageSourceForEnvironment(
		ctx, db.GetArgoPackageSourceForEnvironmentParams(target),
	)
	if errors.Is(err, sql.ErrNoRows) {
		// A legacy source shared by multiple environments is retained for reads.
		// Preparation creates the new stage's source under the project lock.
		err = nil
	}
	result.Connection = connection
	result.ManifestPath = settings.ManifestPath
	result.SourceURL = source.SourceUrl
	result.SettingsKey = argoPackageViewKey(
		settings,
		result.Connection.EnvironmentID,
		result.Connection.Application,
	)
	result.sourceKey = source.SourceKey
	return result, err
}

func (r *Repository) argoSourceOrigin() (string, error) {
	raw, _ := r.StartupLookup("DURPDEPLOY_URL")
	u, err := url.Parse(strings.TrimRight(raw, "/"))
	if err != nil || len(raw) > 1900 || u.Scheme != "https" ||
		u.Hostname() == "" ||
		u.User != nil ||
		u.RawQuery != "" ||
		u.Fragment != "" ||
		u.Path != "" ||
		u.Opaque != "" {
		return "", ErrArgoSource
	}
	return u.String(), nil
}

func (r *Repository) SaveArgoPackageSettings(
	ctx context.Context,
	projectID int64,
	input ArgoPackageInput,
) (ArgoPackageSettings, error) {
	var result ArgoPackageSettings
	checkTarget := input.NewTarget != nil || input.GrantID != ""
	resolved, err := r.resolveArgoSetupTarget(
		ctx,
		projectID,
		input.EnvironmentID,
		input.Revision,
		input.Config,
		input.GrantID,
		input.NewTarget,
	)
	if err != nil {
		return result, err
	}
	config := resolved.Config
	if resolved.Grant.ID != "" {
		destination := resolved.Grant.Application.Destination
		if input.Destination != (argocd.Destination{}) &&
			(input.GrantID != "" || input.NewTarget != nil || input.Destination != destination) {
			return result, argocd.ErrInvalid
		}
		input.Destination = destination
		input.GrantID = resolved.Grant.ID
	}
	if config.Application == "" || input.EnvironmentID <= 0 ||
		input.Revision < 0 {
		return result, argocd.ErrInvalid
	}
	manifestPath, err := argocd.ManifestDirectory(input.ManifestPath)
	if err != nil {
		return result, err
	}
	origin, err := r.argoSourceOrigin()
	if err != nil {
		return result, err
	}
	// Validate the proposed destination and fixed chart source without external writes.
	client, err := argocd.NewClient(config)
	if err != nil {
		return result, err
	}
	defer client.Close()
	if _, err := client.ManagedSpec(argocd.ManagedDefinition{Owner: "validation", RepositoryURL: origin, Chart: "validation", Version: "0.0.0-sha" + strings.Repeat("a", 64), Destination: input.Destination}); err != nil {
		return result, err
	}
	if input.Destination.Server != "" && !resolved.Grant.hasResolvedCluster() {
		u, err := url.Parse(input.Destination.Server)
		if err != nil || u.Scheme != "https" || u.Hostname() == "" ||
			u.User != nil ||
			u.RawQuery != "" ||
			u.Fragment != "" ||
			(u.Path != "" && u.Path != "/") {
			return result, argocd.ErrInvalid
		}
	}
	// Existing direct grants include migrated targets that must remain editable offline.
	if checkTarget &&
		(input.Revision == 0 || resolved.Grant.hasResolvedCluster()) {
		if _, err := client.CheckPackageTarget(ctx, input.Destination); err != nil {
			return result, err
		}
	}
	ciphertext, err := r.sealArgoTarget(resolved)
	if err != nil {
		return result, err
	}
	input.Config, input.ManifestPath = config, manifestPath
	err = r.WithCreationTx(ctx, func(q *db.Queries) error {
		if err := r.saveArgoPackageSettings(
			ctx,
			q,
			projectID,
			input,
			origin,
			ciphertext,
			resolved,
		); err != nil {
			return err
		}
		var err error
		result, err = r.argoPackageSettings(
			ctx,
			q,
			projectID,
			input.EnvironmentID,
		)
		return err
	})
	if err != nil {
		return result, err
	}
	result.Connection.GrantCreated = resolved.newGrant != nil
	return result, nil
}

func (r *Repository) saveArgoPackageSettings(
	ctx context.Context,
	q *db.Queries,
	projectID int64,
	input ArgoPackageInput,
	origin, ciphertext string,
	resolved argoResolvedConnection,
) error {
	old, err := lockArgoConnection(
		ctx,
		q,
		projectID,
		input.Revision,
		input.EnvironmentID,
	)
	if err != nil {
		return err
	}
	if resolved.editKey != "" &&
		argoConnectionEditKey(old) != resolved.editKey {
		return argocd.ErrChanged
	}
	target := argoTargetKey{
		ProjectID:     projectID,
		EnvironmentID: input.EnvironmentID,
	}
	pending, err := q.HasTargetUnsettledArgoSync(
		ctx,
		db.HasTargetUnsettledArgoSyncParams(target),
	)
	if err != nil {
		return err
	}
	previous, err := q.GetArgoPackageConfig(
		ctx,
		db.GetArgoPackageConfigParams(target),
	)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	if input.ExpectedSettingsKey != "" &&
		input.ExpectedSettingsKey != argoPackageKey(previous, old) {
		return argocd.ErrChanged
	}
	identity, settings, unchanged, err := r.argoPackageBinding(
		ctx,
		q,
		old,
		previous,
		input,
	)
	if err != nil {
		return err
	}
	if old.ProjectID != 0 && pending != 0 && !unchanged {
		return argocd.ErrChanged
	}
	if err := r.checkArgoTargetIdentity(
		ctx,
		q,
		target,
		input.Config,
		identity,
		settings.OwnerKey,
		settings.ActiveBundleID,
	); err != nil {
		return err
	}
	if err := r.ensureArgoPackageSource(ctx, q, target, origin); err != nil {
		return err
	}
	encoded, err := json.Marshal(identity)
	if err != nil {
		return err
	}
	if old.ProjectID == 0 {
		err = q.CreateArgoConnection(
			ctx,
			db.CreateArgoConnectionParams{
				ProjectID:        projectID,
				EnvironmentID:    input.EnvironmentID,
				ConfigCiphertext: ciphertext,
				IdentityJson:     string(encoded),
				UpdatedAt:        time.Now().Unix(),
			},
		)
	} else {
		err = q.UpdateArgoConnection(ctx, db.UpdateArgoConnectionParams{ProjectID: projectID, EnvironmentID: input.EnvironmentID, ConfigCiphertext: ciphertext, IdentityJson: string(encoded), UpdatedAt: time.Now().Unix()})
	}
	if err != nil {
		return err
	}
	if err := resolved.newGrant.create(ctx, q); err != nil {
		return err
	}
	if err := r.saveArgoInstanceBinding(
		ctx, q, projectID, input.EnvironmentID, input.GrantID, identity,
	); err != nil {
		return err
	}
	if err := q.DeleteArgoPackageConfig(ctx, db.DeleteArgoPackageConfigParams(target)); err != nil {
		return err
	}
	settings.ProjectID = projectID
	settings.EnvironmentID = input.EnvironmentID
	if err := q.CreateArgoPackageConfig(ctx, settings); err != nil {
		return err
	}
	if !unchanged {
		return q.InvalidateReadyArgoSyncRequests(
			ctx,
			db.InvalidateReadyArgoSyncRequestsParams(target),
		)
	}
	return nil
}

func (r *Repository) argoPackageBinding(
	ctx context.Context,
	q *db.Queries,
	old db.ArgocdConnection,
	previous db.ArgocdPackageConfig,
	input ArgoPackageInput,
) (argocd.Identity, db.CreateArgoPackageConfigParams, bool, error) {
	identity := argocd.Identity{
		Name:        input.Application,
		Namespace:   input.AppNamespace,
		Project:     input.Project,
		Destination: input.Destination,
	}
	settings := db.CreateArgoPackageConfigParams{
		ManifestPath: input.ManifestPath,
		OwnerKey:     uuid.NewString(),
	}
	if old.ProjectID == 0 {
		return identity, settings, false, nil
	}
	oldConfig, err := r.argoConnectionConfig(ctx, q, old)
	if err != nil {
		return identity, settings, false, err
	}
	oldIdentity, err := argoIdentity(old)
	if err != nil {
		return identity, settings, false, err
	}
	sameApplication := previous.ProjectID != 0 &&
		oldConfig.AppNamespace == input.AppNamespace &&
		oldConfig.Application == input.Application &&
		argoEndpointIdentity(oldConfig.URL) == argoEndpointIdentity(input.URL)
	if sameApplication {
		settings.OwnerKey, settings.ActiveBundleID = previous.OwnerKey, previous.ActiveBundleID
		identity.UID = oldIdentity.UID
		if previous.LegacyManifestPath != "" {
			if input.ManifestPath == previous.ManifestPath {
				settings.LegacyManifestPath = previous.LegacyManifestPath
			} else {
				gitRow, gitErr := q.GetProjectGitSteps(ctx, old.ProjectID)
				if gitErr != nil && !errors.Is(gitErr, sql.ErrNoRows) {
					return identity, settings, false, gitErr
				}
				if gitErr == nil && gitRow.AppliedArgocdSnapshot != "" {
					settings.LegacyManifestPath = previous.LegacyManifestPath
				}
			}
		}
	}
	unchanged := sameApplication && oldConfig.Key() == input.Key() &&
		oldConfig.Grant.ID == input.GrantID &&
		previous.ManifestPath == input.ManifestPath &&
		previous.LegacyManifestPath == settings.LegacyManifestPath &&
		oldIdentity.Destination == input.Destination &&
		old.EnvironmentID == input.EnvironmentID
	return identity, settings, unchanged, nil
}

func (r *Repository) ensureArgoPackageSource(
	ctx context.Context,
	q *db.Queries,
	target argoTargetKey,
	origin string,
) error {
	source, err := q.GetArgoPackageSourceForEnvironment(
		ctx, db.GetArgoPackageSourceForEnvironmentParams(target),
	)
	if err == nil {
		if source.SourceUrl != origin+"/argocd/sources/"+source.SourceKey {
			return ErrArgoSource
		}
		return nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	key := uuid.NewString()
	secret := make([]byte, 32)
	if _, err := rand.Read(secret); err != nil {
		return err
	}
	password := hex.EncodeToString(secret)
	encrypted, err := r.secrets.Encrypt(key + "\n" + password)
	if err != nil {
		return err
	}
	return q.CreateArgoPackageSource(
		ctx,
		db.CreateArgoPackageSourceParams{
			ProjectID:            target.ProjectID,
			EnvironmentID:        target.EnvironmentID,
			SourceKey:            key,
			SourceUrl:            origin + "/argocd/sources/" + key,
			CredentialCiphertext: encrypted,
			CredentialHash:       argocd.Digest([]byte(password)),
		},
	)
}

func (r *Repository) argoPackageSourceForPlan(
	ctx context.Context, connection db.ArgocdConnection,
) (db.ArgocdPackageSource, error) {
	target := argoTargetKey{
		ProjectID: connection.ProjectID, EnvironmentID: connection.EnvironmentID,
	}
	params := db.GetArgoPackageSourceForEnvironmentParams(target)
	source, err := r.Queries.GetArgoPackageSourceForEnvironment(ctx, params)
	if !errors.Is(err, sql.ErrNoRows) {
		return source, err
	}
	origin, err := r.argoSourceOrigin()
	if err != nil {
		return source, err
	}
	err = r.WithCreationTx(ctx, func(q *db.Queries) error {
		current, err := lockArgoConnection(
			ctx, q, target.ProjectID, connection.Revision, target.EnvironmentID,
		)
		if err != nil {
			return err
		}
		if current.ConfigCiphertext != connection.ConfigCiphertext {
			return argocd.ErrChanged
		}
		if err := r.ensureArgoPackageSource(ctx, q, target, origin); err != nil {
			return err
		}
		source, err = q.GetArgoPackageSourceForEnvironment(ctx, params)
		return err
	})
	return source, err
}

func argoPackageKey(
	config db.ArgocdPackageConfig,
	connection db.ArgocdConnection,
) string {
	identity, err := argoIdentity(connection)
	if err != nil {
		return ""
	}
	return argoPackageViewKey(config, connection.EnvironmentID, identity)
}

func argoPackageViewKey(
	config db.ArgocdPackageConfig,
	environmentID int64,
	identity argocd.Identity,
) string {
	identity.UID = "" // Creation binds a UID without changing an approved target.
	fields := []any{
		config.OwnerKey,
		config.ManifestPath,
		environmentID,
		identity,
	}
	if config.LegacyManifestPath != "" &&
		config.LegacyManifestPath != config.ManifestPath {
		fields = append(fields, config.LegacyManifestPath)
	}
	encoded, _ := json.Marshal(fields)
	return argocd.Digest(encoded)
}
