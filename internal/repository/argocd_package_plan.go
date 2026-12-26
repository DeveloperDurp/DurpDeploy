package repository

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"os"
	"strconv"
	"strings"
	"time"

	"durpdeploy/internal/argocd"
	"durpdeploy/internal/artifact"
	"durpdeploy/internal/containerenv"
	"durpdeploy/internal/db"
	"github.com/google/uuid"
)

// swagger:model ArgoPackagePlan
type ArgoPackagePlan struct {
	Action                  string              `json:"action"`
	AppProjectToCreate      string              `json:"app_project_to_create,omitempty"`
	AppProjectToUpdate      string              `json:"app_project_to_update,omitempty"`
	AppProjectResourceKinds []string            `json:"app_project_resource_kinds,omitempty"`
	PreviousDestination     *argocd.Destination `json:"previous_destination,omitempty"`
	ID                      string              `json:"id"`
	ReleaseID               int64               `json:"release_id"`
	Fingerprint             string              `json:"fingerprint"`
	ConnectionRevision      int64               `json:"connection_revision"`
	EnvironmentID           int64               `json:"environment_id"`
	EnvironmentName         string              `json:"environment_name"`
	PackageVersion          string              `json:"package_version"`
	PackageSHA256           string              `json:"package_sha256"`
	ManifestSHA256          string              `json:"manifest_sha256"`
	ChartSHA256             string              `json:"chart_sha256"`
	SourceVersion           string              `json:"source_version"`
	GitRepositoryURL        string              `json:"git_repository_url,omitempty"`
	GitCommitSHA            string              `json:"git_commit_sha,omitempty"`
	Destination             argocd.Destination  `json:"destination"`
	CreateNamespace         bool                `json:"create_namespace"`
	Warnings                []string            `json:"warnings,omitempty"`
	Resources               []argocd.Resource   `json:"resources"`
}

// FrozenGitManifestPaths stores the per-environment manifest_path selection
// captured when a Git-backed ArgoCD release is created or refreshed so later
// Git imports moving manifest_path or environment renames cannot break or alter
// older releases.
type FrozenGitManifestPaths struct {
	Default   string            `json:"default,omitempty"`
	Targets   map[string]string `json:"targets,omitempty"`
	TargetIDs map[int64]string  `json:"target_ids,omitempty"`
}

// ArgoGitArtifactKey produces a deterministic <=36-char artifact_key (matching
// SQL Server NVARCHAR(36)) that binds prepared ArgoCD plans and lifecycle
// promotion checks to the release's frozen manifest paths and snapshot revision.
func ArgoGitArtifactKey(manifestPathsJSON, snapshotRevision string) string {
	if (manifestPathsJSON == "" || manifestPathsJSON == "{}") &&
		snapshotRevision == "" {
		return "git"
	}
	payload := manifestPathsJSON
	if snapshotRevision != "" {
		payload = snapshotRevision + "\n" + manifestPathsJSON
	}
	return "git:" + argocd.Digest([]byte(payload))[:32]
}

func resolveFrozenGitManifestPath(
	rawJSON string,
	environmentID int64,
	envName, fallback string,
) (string, error) {
	if rawJSON == "" || rawJSON == "{}" {
		return fallback, nil
	}
	var frozen FrozenGitManifestPaths
	if err := json.Unmarshal([]byte(rawJSON), &frozen); err != nil {
		return "", argocd.ErrChanged
	}
	if p := strings.TrimSpace(frozen.TargetIDs[environmentID]); p != "" {
		return p, nil
	}
	if p := strings.TrimSpace(frozen.Targets[envName]); p != "" {
		return p, nil
	}
	if p := strings.TrimSpace(frozen.Default); p != "" {
		return p, nil
	}
	return fallback, nil
}

func (r *Repository) packageApplication(
	ctx context.Context,
	client *argocd.Client,
	settings db.ArgocdPackageConfig,
) (argocd.ManagedApplication, error) {
	current, err := r.readPackageApplication(ctx, client, settings)
	if errors.Is(err, argocd.ErrMissing) {
		connection, err := argoConnectionRow(
			ctx,
			r.Queries,
			settings.ProjectID,
			settings.EnvironmentID,
		)
		if err != nil {
			return current, err
		}
		identity, err := argoIdentity(connection)
		if err != nil || identity.UID == "" && settings.ActiveBundleID != "" {
			return current, ErrArgoManaged
		}
		return argocd.ManagedApplication{}, nil
	}
	if errors.Is(err, ErrArgoManaged) {
		err = r.checkCancelledArgoPackageCreate(
			ctx,
			r.Queries,
			client,
			current,
			settings,
		)
	}
	if err != nil {
		return argocd.ManagedApplication{}, err
	}
	if current.Application.ActiveOperation != "" {
		return current, ErrArgoManaged
	}
	return current, nil
}

func (r *Repository) readPackageApplication(
	ctx context.Context,
	client *argocd.Client,
	settings db.ArgocdPackageConfig,
) (argocd.ManagedApplication, error) {
	current, err := client.ReadManaged(ctx)
	if err != nil {
		return current, err
	}
	if settings.ActiveBundleID == "" {
		return current, ErrArgoManaged
	}
	connection, err := r.Queries.GetArgoConnectionForEnvironment(
		ctx,
		argoTargetKey{
			ProjectID: settings.ProjectID, EnvironmentID: settings.EnvironmentID,
		},
	)
	if err != nil {
		return current, err
	}
	identity, err := argoIdentity(connection)
	if err != nil || identity.UID == "" ||
		identity.UID != current.Checkpoint.UID {
		return current, ErrArgoManaged
	}
	active, err := r.Queries.GetArgoPackageBundle(ctx, settings.ActiveBundleID)
	if err != nil {
		return current, err
	}
	var definition argocd.ManagedDefinition
	if active.ProjectID != settings.ProjectID ||
		json.Unmarshal([]byte(active.DefinitionJson), &definition) != nil ||
		!client.ManagedMatches(current, definition) ||
		definition.Owner != settings.OwnerKey {
		return current, ErrArgoManaged
	}
	return current, nil
}

func (r *Repository) checkCancelledArgoPackageCreate(
	ctx context.Context,
	q *db.Queries,
	client *argocd.Client,
	current argocd.ManagedApplication,
	settings db.ArgocdPackageConfig,
) error {
	annotation := current.ConfigurationOperation()
	operation, _, hasProof := strings.Cut(annotation, ".")
	if !hasProof || current.Owner != settings.OwnerKey {
		return ErrArgoManaged
	}
	prior, err := q.GetCancelledArgoPackageCreate(
		ctx,
		db.GetCancelledArgoPackageCreateParams{
			OperationKey: operation, ProjectID: settings.ProjectID,
			EnvironmentID: settings.EnvironmentID, CreateIntent: ArgoPackageCreateIntent,
		},
	)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrArgoManaged
	}
	if err != nil {
		return err
	}
	connection, err := q.GetArgoConnectionForEnvironment(
		ctx,
		argoTargetKey{
			ProjectID:     settings.ProjectID,
			EnvironmentID: settings.EnvironmentID,
		},
	)
	if err != nil {
		return err
	}
	config, err := r.argoConnectionConfig(ctx, q, connection)
	if err != nil {
		return err
	}
	identity, err := argoIdentity(connection)
	observed := current.Application.Identity
	var definition argocd.ManagedDefinition
	if err != nil ||
		json.Unmarshal([]byte(prior.DefinitionJson), &definition) != nil {
		return ErrArgoManaged
	}
	if !matchesCancelledArgoPackageUID(
		settings,
		identity.UID,
		observed.UID,
		definition.ReplacesUID,
	) {
		return ErrArgoManaged
	}
	identity.UID = ""
	observed.UID = ""
	if identity != observed ||
		!current.MatchesCreateOperation(
			operation,
			prior.CredentialHash,
		) ||
		prior.ConfigKey != argoPackageConfigKey(
			config.Key(),
			definition.PackageConfigScope(),
		) ||
		!client.ManagedMatches(current, definition) {
		return ErrArgoManaged
	}
	return nil
}

func matchesCancelledArgoPackageUID(
	settings db.ArgocdPackageConfig, bound, observed, replaced string,
) bool {
	if replaced != "" {
		return replaced == bound && bound != observed
	}
	return settings.ActiveBundleID == "" && (bound == "" || bound == observed)
}

func (r *Repository) CurrentArgoPackageCheckpoint(
	ctx context.Context,
	projectID, environmentID int64,
	client *argocd.Client,
) (argocd.ManagedCheckpoint, error) {
	settings, err := r.Queries.GetArgoPackageConfig(
		ctx,
		db.GetArgoPackageConfigParams{
			ProjectID: projectID, EnvironmentID: environmentID,
		},
	)
	if err != nil {
		return argocd.ManagedCheckpoint{}, err
	}
	current, err := r.packageApplication(ctx, client, settings)
	return current.Checkpoint, err
}

func (r *Repository) PrepareArgoPackage(
	ctx context.Context,
	projectID, releaseID int64,
	environmentID ...int64,
) (_ ArgoPackagePlan, resultErr error) {
	var result ArgoPackagePlan
	config, connection, err := r.ArgoConfig(ctx, projectID, environmentID...)
	if err != nil {
		return result, err
	}
	environment, err := r.Queries.GetEnvironment(ctx, connection.EnvironmentID)
	if err != nil {
		return result, err
	}
	target := argoTargetKey{
		ProjectID:     projectID,
		EnvironmentID: connection.EnvironmentID,
	}
	settings, err := r.Queries.GetArgoPackageConfig(
		ctx,
		db.GetArgoPackageConfigParams(target),
	)
	if err != nil {
		return result, err
	}
	source, err := r.argoPackageSourceForPlan(ctx, connection)
	if err != nil {
		return result, err
	}
	identity, err := argoIdentity(connection)
	if err != nil {
		return result, err
	}
	client, err := argocd.NewClient(config)
	if err != nil {
		return result, err
	}
	defer client.Close()
	targetWarnings, err := client.CheckPackageTarget(ctx, identity.Destination)
	if err != nil {
		return result, err
	}
	current, err := r.packageApplication(ctx, client, settings)
	if err != nil {
		return result, err
	}
	var renderInputsDigest string
	helmOpts := argocd.HelmPackage{
		ReleaseName: argocd.ManagedReleaseName(settings.OwnerKey),
		LoadValues: func(ctx context.Context) (argocd.HelmRenderValues, error) {
			values, digest, err := r.argoHelmVariablesWithDigest(
				ctx,
				releaseID,
				connection.EnvironmentID,
				environment.Name,
			)
			if err == nil {
				renderInputsDigest = digest
			}
			return values, err
		},
	}
	var (
		manifest             argocd.ManifestBundle
		artifactRepositoryID sql.NullInt64
		artifactKey          string
		artifactURL          string
		artifactVersion      string
		artifactSHA256       string
		artifactSize         int64
		gitCommitSHA         string
	)
	gitSnap, gitBytes, hasGitSnap, err := r.loadArgoGitSnapshot(
		ctx, projectID, releaseID,
	)
	if err != nil {
		return result, err
	}
	if hasGitSnap {
		releaseRow, relErr := r.Queries.GetRelease(ctx, releaseID)
		if relErr != nil {
			return result, relErr
		}
		renderManifestPath, pathErr := resolveFrozenGitManifestPath(
			gitSnap.ManifestPathsJson,
			connection.EnvironmentID,
			environment.Name,
			settings.ManifestPath,
		)
		if pathErr != nil {
			return result, pathErr
		}
		manifest, err = argocd.ReadManifestZIPBytes(
			ctx,
			gitBytes,
			renderManifestPath,
			identity.Destination.Namespace,
			helmOpts,
		)
		if err != nil {
			return result, err
		}
		artifactKey = ArgoGitArtifactKey(
			gitSnap.ManifestPathsJson,
			gitSnap.SnapshotRevision,
		)
		artifactURL = gitSnap.RepositoryUrl
		artifactVersion = releaseRow.Version
		artifactSHA256 = gitSnap.ArchiveSha256
		artifactSize = gitSnap.ArchiveSize
		gitCommitSHA = gitSnap.CommitSha
	} else {
		pin, download, pullErr := r.pullArgoPackage(ctx, projectID, releaseID)
		if pullErr != nil {
			return result, pullErr
		}
		defer func() { resultErr = errors.Join(resultErr, os.Remove(download.Path)) }()
		zipManifestPath := settings.ManifestPath
		if settings.LegacyManifestPath != "" {
			zipManifestPath = settings.LegacyManifestPath
		}
		manifest, err = argocd.ReadManifestZIP(
			ctx,
			download.Path,
			zipManifestPath,
			identity.Destination.Namespace,
			helmOpts,
		)
		if err != nil {
			return result, err
		}
		artifactRepositoryID = sql.NullInt64{
			Int64: pin.RepositoryID,
			Valid: true,
		}
		artifactKey = pin.ResolutionKey
		artifactURL = pin.Url
		artifactVersion = pin.Version
		artifactSHA256 = download.SHA256
		artifactSize = download.Size
	}
	name := "dd-" + strconv.FormatInt(projectID, 10)
	version, chart, err := argocd.BuildManifestChart(name, manifest)
	if err != nil {
		return result, err
	}
	id := uuid.NewString()
	chartHash := argocd.Digest(chart)
	ciphertext, err := r.secrets.Encrypt(
		source.SourceKey + "/" + id + "/" + chartHash + "\n" + string(chart),
	)
	if err != nil {
		return result, err
	}
	definition := argocd.ManagedDefinition{
		ManifestSHA256: manifest.SHA256,
		Owner:          settings.OwnerKey,
		RepositoryURL:  source.SourceUrl,
		Chart:          name,
		Version:        version,
		Destination:    identity.Destination,
		Preflight:      true,
	}
	if _, err := client.ManagedSpec(definition); err != nil {
		return result, err
	}
	before := current.Checkpoint
	if before.UID != identity.UID {
		definition.ReplacesUID = identity.UID
	}
	if err := checkArgoPackageReconnect(client, settings, current, definition); err != nil {
		return result, err
	}
	definition.AppProjectReadRequired, err = r.activePackageRequiresAppProjectRead(
		ctx,
		settings,
	)
	if err != nil {
		return result, err
	}
	created := func(owner, operation, namespace, uid string) (bool, error) {
		return r.createdArgoAppProject(
			ctx, config, projectID, owner, operation, namespace, uid,
		)
	}
	if err := client.PlanAppProject(ctx, &definition, before.UID == "", created); err != nil {
		return result, err
	}
	warnings, err := client.CheckPackagePermissions(
		ctx,
		definition,
		current,
		"dd-"+source.SourceKey,
	)
	if err != nil {
		return result, err
	}
	definition.Warnings = append(definition.Warnings, targetWarnings...)
	definition.Warnings = append(definition.Warnings, warnings...)
	if before.UID == "" &&
		(definition.AppProject != nil || definition.AppProjectUpdate != nil) {
		definition.Warnings = append(
			definition.Warnings,
			"ArgoCD cannot verify whether Applications outside this token's scope use the same name.",
		)
	}
	definitionJSON, _ := json.Marshal(definition)
	beforeJSON, _ := json.Marshal(before)
	inventoryJSON, _ := json.Marshal(manifest.Inventory)
	fingerprint := argocd.Digest(
		[]byte(
			id + "\n" + connection.ConfigCiphertext + "\n" + string(
				definitionJSON,
			) + "\n" + artifactSHA256 + "\n" + artifactKey + "\n" + gitCommitSHA,
		),
	)
	if renderInputsDigest == "" {
		inputs, err := r.deploymentVariableInputs(ctx, releaseID)
		if err != nil {
			return result, err
		}
		renderInputsDigest, err = resolvedVariablesDigest(
			inputs, connection.EnvironmentID, environment.Name,
		)
		if err != nil {
			return result, err
		}
	}
	candidate := db.CreateArgoPackageBundleParams{
		ID: id, ProjectID: projectID, ReleaseID: releaseID, ConnectionRevision: connection.Revision, EnvironmentID: connection.EnvironmentID, EnvironmentName: environment.Name, ConfigKey: argoPackageConfigKey(config.Key(), definition.PackageConfigScope()), SettingsKey: argoPackageKey(settings, connection), OwnerKey: settings.OwnerKey,
		SourceKey: source.SourceKey, ArtifactRepositoryID: artifactRepositoryID, ArtifactKey: artifactKey, ArtifactUrl: artifactURL, ArtifactVersion: artifactVersion, ArtifactSha256: artifactSHA256, ArtifactSize: artifactSize, GitCommitSha: gitCommitSHA,
		ChartName: name, ChartVersion: version, ChartSha256: chartHash, ChartCiphertext: ciphertext, InventoryJson: string(inventoryJSON), BeforeJson: string(beforeJSON), DefinitionJson: string(definitionJSON), Fingerprint: fingerprint, RenderInputsDigest: renderInputsDigest, CreatedAt: time.Now().Unix(),
	}
	err = r.WithCreationTx(
		ctx,
		func(q *db.Queries) error { return freezeArgoPackageBundle(ctx, q, candidate) },
	)
	if err != nil {
		return result, err
	}
	return r.ArgoPackagePlan(ctx, projectID, id)
}

func (r *Repository) activePackageRequiresAppProjectRead(
	ctx context.Context,
	settings db.ArgocdPackageConfig,
) (bool, error) {
	if settings.ActiveBundleID == "" {
		return false, nil
	}
	bundle, err := r.Queries.GetArgoPackageBundle(ctx, settings.ActiveBundleID)
	if err != nil {
		return false, err
	}
	var definition argocd.ManagedDefinition
	if bundle.ProjectID != settings.ProjectID ||
		json.Unmarshal([]byte(bundle.DefinitionJson), &definition) != nil ||
		definition.Owner != settings.OwnerKey {
		return false, ErrArgoManaged
	}
	// The binding retains the active bundle for the same Application across
	// credential and TLS trust changes, including a legacy target rebind.
	return definition.RequiresAppProjectRead(), nil
}

const ArgoPackageReconnectMessage = "Deploy the original package to reconnect the Application before changing its configuration."

var ErrArgoPackageReconnect = errors.New(
	"reconnecting the ArgoCD Application requires the original package",
)

func checkArgoPackageReconnect(
	client *argocd.Client, settings db.ArgocdPackageConfig,
	current argocd.ManagedApplication, definition argocd.ManagedDefinition,
) error {
	if (settings.ActiveBundleID == "" || definition.ReplacesUID != "") &&
		current.Application.UID != "" &&
		!client.ManagedMatches(current, definition) {
		return ErrArgoPackageReconnect
	}
	return nil
}

func (r *Repository) argoHelmVariablesWithDigest(
	ctx context.Context, releaseID, environmentID int64, envName string,
) (argocd.HelmRenderValues, string, error) {
	var values argocd.HelmRenderValues
	inputs, err := r.deploymentVariableInputs(ctx, releaseID)
	if err != nil {
		return values, "", err
	}
	digest, err := resolvedVariablesDigest(inputs, environmentID, envName)
	if err != nil {
		return values, "", err
	}
	resolved, err := containerenv.ResolveReleaseVariables(inputs, environmentID)
	if err != nil {
		return values, "", err
	}
	globalPaths := map[string]string{}
	scopedPaths := map[string]string{}
	for _, input := range inputs {
		if !input.EnvironmentID.Valid {
			globalPaths[input.Name] = input.HelmPath
		} else if input.EnvironmentID.Int64 == environmentID {
			scopedPaths[input.Name] = input.HelmPath
		}
	}
	values.Variables = make(map[string]string, len(resolved))
	for _, variable := range resolved {
		directPath := argocd.HelmValueVariablePath(variable.Name)
		if !variable.Secret &&
			(directPath != "" ||
				containerenv.ValidateName(variable.Name, false) == nil) {
			values.Variables[variable.Name] = variable.Value
		}
		path := cmp.Or(
			directPath,
			scopedPaths[variable.Name],
			globalPaths[variable.Name],
		)
		if path != "" {
			values.Mappings = append(values.Mappings, argocd.HelmValueMapping{
				Path: path, Variable: variable.Name,
			})
		}
	}
	return values, digest, argocd.ValidateHelmValueMappings(values.Mappings)
}

func (r *Repository) loadArgoGitSnapshot(
	ctx context.Context,
	projectID, releaseID int64,
) (db.ReleaseArgocdGitSnapshot, []byte, bool, error) {
	release, err := r.Queries.GetRelease(ctx, releaseID)
	if err != nil {
		return db.ReleaseArgocdGitSnapshot{}, nil, false, err
	}
	if release.ProjectID != projectID || release.Kind != "deployment" {
		return db.ReleaseArgocdGitSnapshot{}, nil, false, sql.ErrNoRows
	}
	snap, err := r.Queries.GetReleaseArgoGitSnapshot(ctx, releaseID)
	if errors.Is(err, sql.ErrNoRows) {
		return db.ReleaseArgocdGitSnapshot{}, nil, false, nil
	}
	if err != nil {
		return db.ReleaseArgocdGitSnapshot{}, nil, false, err
	}
	if snap.ProjectID != projectID {
		return db.ReleaseArgocdGitSnapshot{}, nil, false, sql.ErrNoRows
	}
	data, err := r.DecryptArgoGitArchive(snap)
	if err != nil {
		return db.ReleaseArgocdGitSnapshot{}, nil, false, err
	}
	return snap, data, true, nil
}

func (r *Repository) pullArgoPackage(
	ctx context.Context,
	projectID, releaseID int64,
) (db.ReleaseArtifact, artifact.Download, error) {
	var download artifact.Download
	release, err := r.Queries.GetRelease(ctx, releaseID)
	if err != nil {
		return db.ReleaseArtifact{}, download, err
	}
	if release.ProjectID != projectID || release.Kind != "deployment" {
		return db.ReleaseArtifact{}, download, sql.ErrNoRows
	}
	pin, err := r.Queries.GetReleaseArtifact(ctx, releaseID)
	if errors.Is(err, sql.ErrNoRows) {
		return pin, download, argocd.ErrManifests
	}
	if err != nil {
		return pin, download, err
	}
	source, err := r.GetPackageRepository(ctx, pin.RepositoryID)
	if err != nil {
		return pin, download, err
	}
	download, err = r.ArtifactClient.Fetch(
		ctx,
		PackageSource(source),
		artifact.Pin{
			URL:     pin.Url,
			Version: pin.Version,
			SHA256:  pin.Sha256,
			Size:    pin.Size,
		},
	)
	if err != nil {
		return pin, download, err
	}
	if err := r.resolveReleaseArtifactDownload(ctx, pin, download); err != nil {
		return pin, artifact.Download{}, errors.Join(
			err,
			os.Remove(download.Path),
		)
	}
	return pin, download, nil
}

func freezeArgoPackageBundle(
	ctx context.Context,
	q *db.Queries,
	candidate db.CreateArgoPackageBundleParams,
) error {
	current, err := lockArgoConnection(
		ctx,
		q,
		candidate.ProjectID,
		candidate.ConnectionRevision,
		candidate.EnvironmentID,
	)
	if err != nil {
		return err
	}
	currentSettings, err := q.GetArgoPackageConfig(
		ctx,
		db.GetArgoPackageConfigParams{
			ProjectID: candidate.ProjectID, EnvironmentID: candidate.EnvironmentID,
		},
	)
	if err != nil {
		return err
	}
	if argoPackageKey(
		currentSettings,
		current,
	) != candidate.SettingsKey {
		return argocd.ErrChanged
	}
	if err := lockRelease(ctx, q, candidate.ReleaseID); err != nil {
		return err
	}
	if candidate.ArtifactRepositoryID.Valid {
		if _, err := q.GetReleaseArgoGitSnapshot(
			ctx,
			candidate.ReleaseID,
		); err == nil {
			return argocd.ErrChanged
		} else if !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		currentPin, err := q.GetReleaseArtifact(ctx, candidate.ReleaseID)
		if err != nil {
			return err
		}
		if currentPin.RepositoryID != candidate.ArtifactRepositoryID.Int64 ||
			currentPin.Url != candidate.ArtifactUrl ||
			currentPin.Version != candidate.ArtifactVersion ||
			currentPin.ResolutionKey != candidate.ArtifactKey {
			return argocd.ErrChanged
		}
		if currentPin.Sha256 != candidate.ArtifactSha256 ||
			currentPin.Size != candidate.ArtifactSize {
			return artifact.ErrChecksum
		}
	} else {
		gitSnap, err := q.GetReleaseArgoGitSnapshot(ctx, candidate.ReleaseID)
		if err != nil {
			return err
		}
		if gitSnap.RepositoryUrl != candidate.ArtifactUrl ||
			gitSnap.CommitSha != candidate.GitCommitSha ||
			ArgoGitArtifactKey(
				gitSnap.ManifestPathsJson,
				gitSnap.SnapshotRevision,
			) != candidate.ArtifactKey ||
			gitSnap.ArchiveSha256 != candidate.ArtifactSha256 ||
			gitSnap.ArchiveSize != candidate.ArtifactSize {
			return argocd.ErrChanged
		}
	}
	return q.CreateArgoPackageBundle(ctx, candidate)
}

func (r *Repository) ArgoPackagePlan(
	ctx context.Context,
	projectID int64,
	id string,
) (ArgoPackagePlan, error) {
	bundle, err := r.Queries.GetArgoPackageBundle(ctx, id)
	if err != nil {
		return ArgoPackagePlan{}, err
	}
	if bundle.ProjectID != projectID {
		return ArgoPackagePlan{}, sql.ErrNoRows
	}
	return describeArgoPackagePlan(bundle)
}

func (r *Repository) ArgoPackageReview(
	ctx context.Context,
	settings ArgoPackageSettings,
	releaseID int64,
	id string,
) (ArgoPackagePlan, error) {
	bundle, err := r.Queries.GetArgoPackageBundle(ctx, id)
	if err != nil {
		return ArgoPackagePlan{}, err
	}
	connection := settings.Connection
	sourceKey := settings.sourceKey
	if sourceKey == "" {
		source, err := r.Queries.GetArgoPackageSourceForEnvironment(
			ctx, db.GetArgoPackageSourceForEnvironmentParams{
				ProjectID: connection.ProjectID, EnvironmentID: connection.EnvironmentID,
			},
		)
		if err != nil {
			return ArgoPackagePlan{}, argocd.ErrChanged
		}
		sourceKey = source.SourceKey
	}
	if bundle.ProjectID != connection.ProjectID ||
		bundle.EnvironmentID != connection.EnvironmentID ||
		bundle.ReleaseID != releaseID ||
		bundle.ConnectionRevision != connection.Revision ||
		bundle.SettingsKey != settings.SettingsKey ||
		!matchesArgoPackageConfig(bundle, connection.configKey) ||
		bundle.SourceKey != sourceKey {
		return ArgoPackagePlan{}, argocd.ErrChanged
	}
	if err := verifyArgoBundleSource(
		ctx, r.Queries, releaseID, bundle,
	); err != nil {
		return ArgoPackagePlan{}, err
	}
	return describeArgoPackagePlan(bundle)
}

func verifyArgoBundleSource(
	ctx context.Context,
	q *db.Queries,
	releaseID int64,
	bundle db.ArgocdPackageBundle,
) error {
	if bundle.ArtifactRepositoryID.Valid {
		if _, err := q.GetReleaseArgoGitSnapshot(
			ctx,
			releaseID,
		); err == nil {
			return argocd.ErrChanged
		} else if !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		pin, err := q.GetReleaseArtifact(ctx, releaseID)
		if err != nil {
			return err
		}
		if !argoPackagePinMatches(pin, bundle) {
			return argocd.ErrChanged
		}
		return nil
	}
	gitSnap, err := q.GetReleaseArgoGitSnapshot(ctx, releaseID)
	if err != nil {
		return err
	}
	if gitSnap.RepositoryUrl != bundle.ArtifactUrl ||
		gitSnap.CommitSha != bundle.GitCommitSha ||
		ArgoGitArtifactKey(
			gitSnap.ManifestPathsJson,
			gitSnap.SnapshotRevision,
		) != bundle.ArtifactKey ||
		gitSnap.ArchiveSha256 != bundle.ArtifactSha256 ||
		gitSnap.ArchiveSize != bundle.ArtifactSize {
		return argocd.ErrChanged
	}
	return nil
}

func argoPackagePinMatches(
	pin db.ReleaseArtifact,
	bundle db.ArgocdPackageBundle,
) bool {
	return bundle.ArtifactRepositoryID.Valid &&
		pin.RepositoryID == bundle.ArtifactRepositoryID.Int64 &&
		pin.ResolutionKey == bundle.ArtifactKey &&
		pin.Url == bundle.ArtifactUrl &&
		pin.Version == bundle.ArtifactVersion &&
		pin.Sha256 == bundle.ArtifactSha256 &&
		pin.Size == bundle.ArtifactSize
}

func argoPackageConfigKey(key, namespaceScope string) string {
	if namespaceScope == "" {
		return key
	}
	// Earlier servers compare the unversioned key and refuse shared plans.
	return argocd.Digest(
		[]byte("argo-package-shared\x00" + key + "\x00" + namespaceScope),
	)
}

func matchesArgoPackageConfig(bundle db.ArgocdPackageBundle, key string) bool {
	var definition argocd.ManagedDefinition
	return json.Unmarshal([]byte(bundle.DefinitionJson), &definition) == nil &&
		bundle.ConfigKey == argoPackageConfigKey(
			key,
			definition.PackageConfigScope(),
		)
}

func describeArgoPackagePlan(
	bundle db.ArgocdPackageBundle,
) (ArgoPackagePlan, error) {
	var result ArgoPackagePlan
	var definition argocd.ManagedDefinition
	var before argocd.ManagedCheckpoint
	if json.Unmarshal([]byte(bundle.BeforeJson), &before) != nil {
		return result, argocd.ErrChanged
	}
	result.Action = "create"
	if before.UID != "" {
		result.Action = "update"
		result.PreviousDestination = &before.Destination
	}
	if json.Unmarshal([]byte(bundle.DefinitionJson), &definition) != nil ||
		json.Unmarshal([]byte(bundle.InventoryJson), &result.Resources) != nil {
		return result, argocd.ErrChanged
	}
	result.ID = bundle.ID
	result.ReleaseID = bundle.ReleaseID
	result.Fingerprint = bundle.Fingerprint
	result.ConnectionRevision = bundle.ConnectionRevision
	result.EnvironmentID = bundle.EnvironmentID
	result.EnvironmentName = bundle.EnvironmentName
	result.PackageVersion = bundle.ArtifactVersion
	result.PackageSHA256 = bundle.ArtifactSha256
	result.ManifestSHA256 = definition.ManifestSHA256
	result.ChartSHA256 = bundle.ChartSha256
	result.SourceVersion = bundle.ChartVersion
	if !bundle.ArtifactRepositoryID.Valid && bundle.GitCommitSha != "" {
		result.GitRepositoryURL = bundle.ArtifactUrl
		result.GitCommitSHA = bundle.GitCommitSha
	}
	result.Destination = definition.Destination
	result.AppProjectToCreate = definition.AppProjectName()
	result.AppProjectToUpdate = definition.AppProjectUpdateName()
	result.AppProjectResourceKinds = definition.AppProjectUpdateResourceKinds()
	result.CreateNamespace = definition.NamespaceServer != ""
	result.Warnings = definition.Warnings
	return result, nil
}
