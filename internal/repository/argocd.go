package repository

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"durpdeploy/internal/argocd"
	"durpdeploy/internal/db"
	"golang.org/x/net/idna"
)

// swagger:model ArgoConnection
type ArgoConnection struct {
	SourceMode      string          `json:"source_mode"`
	ProjectID       int64           `json:"project_id"`
	EnvironmentID   int64           `json:"environment_id"`
	EnvironmentName string          `json:"environment_name"`
	Revision        int64           `json:"revision"`
	GrantID         string          `json:"instance_target_id,omitempty"`
	GrantCreated    bool            `json:"-"`
	EditKey         string          `json:"-"`
	InstanceID      string          `json:"instance_id,omitempty"`
	InstanceName    string          `json:"instance_name,omitempty"`
	URL             string          `json:"url"`
	CA              string          `json:"ca"`
	TokenConfigured bool            `json:"token_configured"`
	Application     argocd.Identity `json:"application"`
	configKey       string
}

// ArgoTarget identifies a configured environment without loading its credentials.
type ArgoTarget struct {
	SourceMode      string          `json:"source_mode"`
	EnvironmentID   int64           `json:"environment_id"`
	EnvironmentName string          `json:"environment_name"`
	Application     argocd.Identity `json:"application"`
}

var ErrArgoTargetRequired = errors.New(
	"select an ArgoCD environment for this project",
)
var ErrArgoDuplicateTarget = errors.New(
	"this ArgoCD Application or workload destination is already linked to another environment",
)

type argoTargetKey = db.GetArgoConnectionForEnvironmentParams

func argoConnectionRow(
	ctx context.Context,
	q *db.Queries,
	projectID int64,
	environmentID ...int64,
) (db.ArgocdConnection, error) {
	if len(environmentID) != 0 && environmentID[0] != 0 {
		return q.GetArgoConnectionForEnvironment(ctx, argoTargetKey{
			ProjectID: projectID, EnvironmentID: environmentID[0],
		})
	}
	rows, err := q.ListArgoConnections(ctx, projectID)
	if err != nil {
		return db.ArgocdConnection{}, err
	}
	switch len(rows) {
	case 0:
		return db.ArgocdConnection{}, sql.ErrNoRows
	case 1:
		return rows[0], nil
	default:
		return db.ArgocdConnection{}, ErrArgoTargetRequired
	}
}

func (r *Repository) ArgoTargets(
	ctx context.Context,
	projectID int64,
) ([]ArgoTarget, error) {
	rows, err := r.Queries.ListArgoConnections(ctx, projectID)
	if err != nil {
		return nil, err
	}
	targets := make([]ArgoTarget, 0, len(rows))
	for _, row := range rows {
		environment, err := r.Queries.GetEnvironment(ctx, row.EnvironmentID)
		if err != nil {
			return nil, err
		}
		identity, err := argoIdentity(row)
		if err != nil {
			return nil, err
		}
		mode, err := argoSourceMode(ctx, r.Queries, argoTargetKey{
			ProjectID: projectID, EnvironmentID: row.EnvironmentID,
		})
		if err != nil {
			return nil, err
		}
		targets = append(targets, ArgoTarget{
			SourceMode:    mode,
			EnvironmentID: row.EnvironmentID, EnvironmentName: environment.Name,
			Application: identity,
		})
	}
	return targets, nil
}

func argoSourceMode(
	ctx context.Context,
	q *db.Queries,
	target argoTargetKey,
) (string, error) {
	_, err := q.GetArgoPackageConfig(ctx, db.GetArgoPackageConfigParams(target))
	switch {
	case err == nil:
		return "package", nil
	case errors.Is(err, sql.ErrNoRows):
		return "existing_source", nil
	default:
		return "", err
	}
}

func (r *Repository) encryptArgoConfig(config argocd.Config) (string, error) {
	if r.secrets == nil {
		return "", errors.New("ArgoCD credentials require secret encryption")
	}
	encoded, err := json.Marshal(config)
	if err != nil {
		return "", err
	}
	return r.secrets.Encrypt(string(encoded))
}

func (r *Repository) decryptArgoConfig(
	ciphertext string,
) (argocd.Config, error) {
	if r.secrets == nil {
		return argocd.Config{}, errors.New(
			"ArgoCD credentials require secret encryption",
		)
	}
	plain, err := r.secrets.Decrypt(ciphertext)
	if err != nil {
		return argocd.Config{}, err
	}
	var config argocd.Config
	if json.Unmarshal([]byte(plain), &config) != nil {
		return config, argocd.ErrInvalid
	}
	return config, config.Validate()
}

func argoIdentity(row db.ArgocdConnection) (argocd.Identity, error) {
	var identity argocd.Identity
	if err := json.Unmarshal([]byte(row.IdentityJson), &identity); err != nil {
		return identity, argocd.ErrChanged
	}
	return identity, nil
}

func (r *Repository) ArgoConfig(
	ctx context.Context,
	projectID int64,
	environmentID ...int64,
) (argocd.Config, db.ArgocdConnection, error) {
	resolved, row, err := r.resolveArgoConnection(
		ctx,
		projectID,
		environmentID...)
	return resolved.Config, row, err
}

func (r *Repository) resolveArgoConnection(
	ctx context.Context,
	projectID int64,
	environmentID ...int64,
) (argoResolvedConnection, db.ArgocdConnection, error) {
	return r.loadArgoConnection(ctx, r.Queries, projectID, environmentID...)
}

func (r *Repository) loadArgoConnection(
	ctx context.Context, q *db.Queries, projectID int64, environmentID ...int64,
) (argoResolvedConnection, db.ArgocdConnection, error) {
	row, err := argoConnectionRow(ctx, q, projectID, environmentID...)
	if err != nil {
		return argoResolvedConnection{}, row, err
	}
	resolved, err := r.argoConnectionConfig(ctx, q, row)
	return resolved, row, err
}

func (r *Repository) ArgoConnection(
	ctx context.Context,
	projectID int64,
	environmentID ...int64,
) (ArgoConnection, error) {
	return r.argoConnection(ctx, r.Queries, projectID, environmentID...)
}

func (r *Repository) argoConnection(
	ctx context.Context, q *db.Queries, projectID int64, environmentID ...int64,
) (ArgoConnection, error) {
	config, row, err := r.loadArgoConnection(
		ctx,
		q,
		projectID,
		environmentID...)
	if err != nil {
		return ArgoConnection{}, err
	}
	identity, err := argoIdentity(row)
	if err != nil {
		return ArgoConnection{}, err
	}
	environment, err := q.GetEnvironment(ctx, row.EnvironmentID)
	if err != nil {
		return ArgoConnection{}, err
	}
	mode, err := argoSourceMode(ctx, q, argoTargetKey{
		ProjectID: projectID, EnvironmentID: row.EnvironmentID,
	})
	if err != nil {
		return ArgoConnection{}, err
	}
	return ArgoConnection{
		SourceMode:      mode,
		ProjectID:       projectID,
		EnvironmentID:   row.EnvironmentID,
		EnvironmentName: environment.Name,
		Revision:        row.Revision,
		EditKey:         argoConnectionEditKey(row),
		GrantID:         config.Grant.ID,
		InstanceID:      config.Grant.InstanceID,
		InstanceName:    config.Grant.InstanceName,
		URL:             config.URL,
		CA:              config.CA,
		TokenConfigured: config.Token != "",
		Application:     identity,
		configKey:       config.Key(),
	}, err
}

func (r *Repository) resolveArgoConfig(
	ctx context.Context,
	projectID int64,
	config argocd.Config,
	environmentID ...int64,
) (argocd.Config, error) {
	config = normalizeArgoConfig(config)
	if config.Token == "" {
		row, err := argoConnectionRow(
			ctx,
			r.Queries,
			projectID,
			environmentID...)
		if err != nil {
			return config, argocd.ErrInvalid
		}
		old, err := r.decryptArgoConfig(row.ConfigCiphertext)
		if err != nil {
			return config, argocd.ErrInvalid
		}
		// A blank credential can only stay with its original endpoint and trust.
		if config.Key() != old.Key() {
			return config, argocd.ErrInvalid
		}
		config.Token = old.Token
	}
	return config, config.Validate()
}

func normalizeArgoConfig(config argocd.Config) argocd.Config {
	config.URL = strings.TrimRight(strings.TrimSpace(config.URL), "/")
	config.CA = strings.ReplaceAll(config.CA, "\r\n", "\n")
	return config
}

func (r *Repository) DiscoverArgoApplications(
	ctx context.Context,
	projectID int64,
	config argocd.Config,
	environmentID ...int64,
) ([]argocd.Application, error) {
	if config.CertificatePin != "" {
		return nil, argocd.ErrInvalid
	}
	if config.Token == "" {
		saved, row, err := r.resolveArgoConnection(
			ctx,
			projectID,
			environmentID...)
		if err == nil && saved.Grant.ID != "" {
			config.CertificatePin = saved.CertificatePin
			if normalizeArgoConfig(config).Key() != saved.Key() {
				return nil, ErrArgoInstanceAccess
			}
			return r.DiscoverArgoInstanceApplication(
				ctx, projectID, row.EnvironmentID, saved.Grant.ID,
			)
		}
	}
	config, err := r.resolveArgoConfig(ctx, projectID, config, environmentID...)
	if err != nil {
		return nil, err
	}
	client, err := argocd.NewClient(config)
	if err != nil {
		return nil, err
	}
	defer client.Close()
	return client.List(ctx)
}

func (r *Repository) SaveArgoConnection(
	ctx context.Context,
	projectID, expectedRevision, environmentID int64,
	config argocd.Config,
	instanceTargets ...string,
) (ArgoConnection, error) {
	var grantID string
	if len(instanceTargets) != 0 {
		grantID = instanceTargets[0]
	}
	return r.saveArgoConnection(
		ctx, projectID, expectedRevision, environmentID, config, grantID, nil,
	)
}

// AuthorizeArgoConnection binds the proposed existing Application and its
// grant together. Callers must require the global administrator role.
func (r *Repository) AuthorizeArgoConnection(
	ctx context.Context,
	projectID, expectedRevision, environmentID int64,
	target ArgoNewTargetInput,
) (ArgoConnection, error) {
	return r.saveArgoConnection(
		ctx,
		projectID,
		expectedRevision,
		environmentID,
		argocd.Config{},
		"",
		&target,
	)
}

func (r *Repository) saveArgoConnection(
	ctx context.Context,
	projectID, expectedRevision, environmentID int64,
	config argocd.Config,
	grantID string,
	target *ArgoNewTargetInput,
) (ArgoConnection, error) {
	resolved, err := r.resolveArgoSetupTarget(
		ctx,
		projectID,
		environmentID,
		expectedRevision,
		config,
		grantID,
		target,
	)
	if err != nil {
		return ArgoConnection{}, err
	}
	config = resolved.Config
	grantID = resolved.Grant.ID
	if config.Application == "" || environmentID <= 0 {
		return ArgoConnection{}, argocd.ErrInvalid
	}
	client, err := argocd.NewClient(config)
	if err != nil {
		return ArgoConnection{}, err
	}
	defer client.Close()
	if _, err := client.CheckApplicationPermissions(ctx, "get", "sync"); err != nil {
		return ArgoConnection{}, err
	}
	application, err := client.Get(ctx, false)
	if err != nil {
		return ArgoConnection{}, err
	}
	if !argoGrantedIdentity(resolved.Grant, application.Identity) {
		return ArgoConnection{}, ErrArgoInstanceAccess
	}
	ciphertext, err := r.sealArgoTarget(resolved)
	if err != nil {
		return ArgoConnection{}, err
	}
	candidate := db.ArgocdConnection{
		ProjectID:        projectID,
		Revision:         expectedRevision,
		EnvironmentID:    environmentID,
		ConfigCiphertext: ciphertext,
	}
	var saved ArgoConnection
	err = r.WithCreationTx(ctx, func(q *db.Queries) error {
		if err := r.saveExistingArgoConnection(
			ctx,
			q,
			candidate,
			resolved,
			application.Identity,
		); err != nil {
			return err
		}
		if err := resolved.newGrant.create(ctx, q); err != nil {
			return err
		}
		if err := r.saveArgoInstanceBinding(
			ctx, q, projectID, environmentID, grantID, application.Identity,
		); err != nil {
			return err
		}
		var err error
		saved, err = r.argoConnection(ctx, q, projectID, environmentID)
		return err
	})
	if err != nil {
		return ArgoConnection{}, err
	}
	saved.GrantCreated = resolved.newGrant != nil
	return saved, nil
}

func (r *Repository) saveExistingArgoConnection(
	ctx context.Context,
	q *db.Queries,
	candidate db.ArgocdConnection,
	resolved argoResolvedConnection,
	identity argocd.Identity,
) error {
	projectID, expectedRevision, environmentID := candidate.ProjectID, candidate.Revision, candidate.EnvironmentID
	ciphertext := candidate.ConfigCiphertext
	encoded, _ := json.Marshal(identity)
	identityJSON := string(encoded)
	old, err := lockArgoConnection(
		ctx,
		q,
		projectID,
		expectedRevision,
		environmentID,
	)
	if err != nil {
		return err
	}
	if resolved.editKey != "" &&
		argoConnectionEditKey(old) != resolved.editKey {
		return argocd.ErrChanged
	}
	target := argoTargetKey{ProjectID: projectID, EnvironmentID: environmentID}
	if err := r.checkArgoTargetIdentity(
		ctx, q, target, resolved.Config, identity, "", "",
	); err != nil {
		return err
	}
	if old.ProjectID != 0 {
		if err := dropArgoPackageMode(ctx, q, target); err != nil {
			return err
		}
		if err := r.invalidateArgoConnectionChange(
			ctx, q, old, resolved.Config, identity, resolved.Grant.ID,
		); err != nil {
			return err
		}
		return q.UpdateArgoConnection(ctx, db.UpdateArgoConnectionParams{
			EnvironmentID:    environmentID,
			ConfigCiphertext: ciphertext, IdentityJson: identityJSON,
			UpdatedAt: time.Now().Unix(), ProjectID: projectID})
	}
	return q.CreateArgoConnection(
		ctx,
		db.CreateArgoConnectionParams{ProjectID: projectID,
			EnvironmentID:    environmentID,
			ConfigCiphertext: ciphertext, IdentityJson: identityJSON, UpdatedAt: time.Now().Unix()},
	)
}

func dropArgoPackageMode(
	ctx context.Context,
	q *db.Queries,
	target argoTargetKey,
) error {
	_, err := q.GetArgoPackageConfig(ctx, db.GetArgoPackageConfigParams(target))
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	pending, err := q.HasTargetUnsettledArgoSync(
		ctx,
		db.HasTargetUnsettledArgoSyncParams(target),
	)
	if err != nil {
		return err
	}
	if pending != 0 {
		return argocd.ErrChanged
	}
	if err := q.InvalidateReadyArgoSyncRequests(ctx, db.InvalidateReadyArgoSyncRequestsParams(target)); err != nil {
		return err
	}
	return q.DeleteArgoPackageConfig(
		ctx,
		db.DeleteArgoPackageConfigParams(target),
	)
}

func lockArgoConnection(
	ctx context.Context,
	q *db.Queries,
	projectID, expectedRevision, environmentID int64,
) (db.ArgocdConnection, error) {
	if err := lockArgoTargetScope(ctx, q, projectID, environmentID); err != nil {
		return db.ArgocdConnection{}, err
	}
	old, err := q.GetArgoConnectionForEnvironment(ctx, argoTargetKey{
		ProjectID: projectID, EnvironmentID: environmentID,
	})
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return old, err
	}
	if old.Revision != expectedRevision {
		return old, argocd.ErrChanged
	}
	return old, nil
}

func lockArgoTargetScope(
	ctx context.Context, q *db.Queries, projectID, environmentID int64,
) error {
	if count, err := q.LockDeploymentEnvironment(ctx, environmentID); err != nil {
		return err
	} else if count != 1 {
		return ErrArgoEnvironment
	}
	if count, err := q.LockProject(ctx, projectID); err != nil {
		return err
	} else if count != 1 {
		return sql.ErrNoRows
	}
	return nil
}

func (r *Repository) checkArgoTargetIdentity(
	ctx context.Context,
	q *db.Queries,
	target argoTargetKey,
	config argocd.Config,
	identity argocd.Identity,
	ownerKey, activeBundleID string,
) error {
	var candidateServers []string
	if identity.Destination.Server == "" && activeBundleID != "" {
		active, recorded, err := argoBundleDestination(
			ctx, q, target.ProjectID, ownerKey, activeBundleID,
		)
		if err != nil {
			return err
		}
		if identity.Destination == active {
			candidateServers = recorded
		}
	}
	rows, err := q.ListArgoConnections(ctx, target.ProjectID)
	if err != nil {
		return err
	}
	for _, row := range rows {
		if row.EnvironmentID == target.EnvironmentID {
			continue
		}
		peer, err := argoIdentity(row)
		if err != nil {
			return err
		}
		if identity.UID != "" && identity.UID == peer.UID {
			return ErrArgoDuplicateTarget
		}
		active, activeServers, err := argoActivePackageDestination(ctx, q, row)
		if err != nil {
			return err
		}
		sameNamespace := identity.Destination.Namespace != "" &&
			(identity.Destination.Namespace == peer.Destination.Namespace ||
				identity.Destination.Namespace == active.Namespace)
		sameApplication := identity.Name == peer.Name &&
			identity.Namespace == peer.Namespace
		if !sameNamespace && !sameApplication {
			continue
		}
		peerConfig, err := r.argoConnectionConfig(ctx, q, row)
		if err != nil {
			return err
		}
		sameController := argoEndpointIdentity(
			peerConfig.URL,
		) == argoEndpointIdentity(
			config.URL,
		)
		if sameApplication && sameController {
			return ErrArgoDuplicateTarget
		}
		if argoDestinationConflict(
			identity.Destination,
			active,
			candidateServers,
			activeServers,
			sameController,
		) || (peer.Destination != active && argoDestinationConflict(
			identity.Destination,
			peer.Destination,
			candidateServers,
			nil,
			sameController,
		)) {
			return ErrArgoDuplicateTarget
		}
	}
	return nil
}

func argoActivePackageDestination(
	ctx context.Context, q *db.Queries, row db.ArgocdConnection,
) (argocd.Destination, []string, error) {
	settings, err := q.GetArgoPackageConfig(ctx, db.GetArgoPackageConfigParams{
		ProjectID: row.ProjectID, EnvironmentID: row.EnvironmentID,
	})
	if errors.Is(err, sql.ErrNoRows) {
		return argocd.Destination{}, nil, nil
	}
	if err != nil || settings.ActiveBundleID == "" {
		return argocd.Destination{}, nil, err
	}
	return argoBundleDestination(
		ctx, q, row.ProjectID, settings.OwnerKey, settings.ActiveBundleID,
	)
}

func argoBundleDestination(
	ctx context.Context,
	q *db.Queries,
	projectID int64,
	ownerKey, bundleID string,
) (argocd.Destination, []string, error) {
	var definition argocd.ManagedDefinition
	bundle, err := q.GetArgoPackageBundle(ctx, bundleID)
	if err != nil {
		return definition.Destination, nil, err
	}
	if bundle.ProjectID != projectID ||
		json.Unmarshal([]byte(bundle.DefinitionJson), &definition) != nil ||
		definition.Owner != ownerKey {
		return argocd.Destination{}, nil, argocd.ErrChanged
	}
	var recorded []string
	if definition.Destination.Server == "" &&
		definition.Destination.Namespace != "" {
		recorded = argoDefinitionRecordedServers(definition)
	}
	return definition.Destination, recorded, nil
}

func argoDefinitionRecordedServers(
	definition argocd.ManagedDefinition,
) []string {
	var servers []string
	add := func(server string) {
		if server != "" && !slices.Contains(servers, server) {
			servers = append(servers, server)
		}
	}
	add(definition.NamespaceServer)
	if definition.AppProject != nil {
		add(definition.AppProject.Server)
	}
	if definition.AppProjectUpdate != nil {
		add(definition.AppProjectUpdate.Server)
	}
	return servers
}

func argoDestinationConflict(
	candidate, peer argocd.Destination,
	candidateServers, peerServers []string,
	sameController bool,
) bool {
	if candidate.Namespace == "" || candidate.Namespace != peer.Namespace {
		return false
	}
	candidateServer := argoEndpointIdentity(candidate.Server)
	peerServer := argoEndpointIdentity(peer.Server)
	if candidateServer != "" && peerServer != "" {
		return argoServerConflict(candidateServer, peerServer, sameController)
	}
	if sameController {
		if candidateServer == "" && peerServer == "" {
			return candidate.Name == "" || peer.Name == "" ||
				candidate.Name == peer.Name
		}
		return true
	}
	// Across controllers, compare resolved server URLs (configured or
	// recorded by a retained active bundle). Any side without a resolved
	// server URL cannot be proven distinct from the other cluster.
	leftServers := argoResolvedServers(candidateServer, candidateServers)
	rightServers := argoResolvedServers(peerServer, peerServers)
	if len(leftServers) == 0 || len(rightServers) == 0 {
		return true
	}
	for _, left := range leftServers {
		for _, right := range rightServers {
			if argoServerConflict(left, right, false) {
				return true
			}
		}
	}
	return false
}

func argoResolvedServers(server string, recorded []string) []string {
	if server != "" {
		return []string{server}
	}
	resolved := make([]string, 0, len(recorded))
	for _, value := range recorded {
		if normalized := argoEndpointIdentity(value); normalized != "" {
			resolved = append(resolved, normalized)
		}
	}
	return resolved
}

func argoServerConflict(
	leftServer, rightServer string,
	sameController bool,
) bool {
	if leftServer == "" || rightServer == "" {
		return true
	}
	// In-cluster addresses are relative to their ArgoCD controller.
	if argoInClusterServer(leftServer) && argoInClusterServer(rightServer) {
		return sameController
	}
	return leftServer == rightServer
}

func argoInClusterServer(server string) bool {
	return server == "https://kubernetes.default.svc:443" ||
		server == "https://kubernetes.default.svc.cluster.local:443"
}

func argoEndpointIdentity(address string) string {
	endpoint, err := url.Parse(address)
	if err != nil || endpoint.Hostname() == "" {
		return address
	}
	host := endpoint.Hostname()
	if ascii, err := idna.Lookup.ToASCII(host); err == nil {
		host = ascii
	}
	host = strings.TrimSuffix(strings.ToLower(host), ".")
	if ip := net.ParseIP(host); ip != nil {
		host = ip.String()
	}
	port := endpoint.Port()
	if number, err := strconv.Atoi(port); err == nil {
		port = strconv.Itoa(number)
	} else if endpoint.Scheme == "https" {
		port = "443"
	} else if endpoint.Scheme == "http" {
		port = "80"
	}
	return endpoint.Scheme + "://" + net.JoinHostPort(host, port) +
		strings.TrimRight(endpoint.JoinPath().EscapedPath(), "/")
}

func (r *Repository) invalidateArgoConnectionChange(
	ctx context.Context,
	q *db.Queries,
	old db.ArgocdConnection,
	config argocd.Config,
	identity argocd.Identity,
	grantID string,
) error {
	target := argoTargetKey{
		ProjectID:     old.ProjectID,
		EnvironmentID: old.EnvironmentID,
	}
	active, err := q.HasTargetUnsettledArgoSync(
		ctx,
		db.HasTargetUnsettledArgoSyncParams(target),
	)
	if err != nil {
		return err
	}
	oldConfig, err := r.argoConnectionConfig(ctx, q, old)
	if err != nil {
		return err
	}
	oldIdentity, err := argoIdentity(old)
	if err != nil {
		return err
	}
	changed := oldConfig.Key() != config.Key() || oldIdentity != identity ||
		oldConfig.Grant.ID != grantID
	if !changed {
		return nil
	}
	if active != 0 {
		return argocd.ErrChanged
	}
	// An empty key durably invalidates the ready snapshot, even if
	// this connection later returns to its original values.
	return q.InvalidateReadyArgoSyncRequests(
		ctx,
		db.InvalidateReadyArgoSyncRequestsParams(target),
	)
}

func (r *Repository) RemoveArgoConnection(
	ctx context.Context,
	projectID, expectedRevision int64,
	environmentID ...int64,
) error {
	return r.removeArgoConnection(
		ctx,
		projectID,
		expectedRevision,
		"",
		environmentID...)
}

func (r *Repository) RemoveArgoConnectionFromForm(
	ctx context.Context, projectID, expectedRevision, environmentID int64,
	editKey string,
) error {
	if editKey == "" {
		return argocd.ErrChanged
	}
	return r.removeArgoConnection(
		ctx,
		projectID,
		expectedRevision,
		editKey,
		environmentID,
	)
}

func (r *Repository) removeArgoConnection(
	ctx context.Context,
	projectID, expectedRevision int64,
	editKey string,
	environmentID ...int64,
) error {
	return r.WithCreationTx(ctx, func(q *db.Queries) error {
		if _, err := q.LockProject(ctx, projectID); err != nil {
			return err
		}
		row, err := argoConnectionRow(ctx, q, projectID, environmentID...)
		if err != nil {
			return err
		}
		if row.Revision != expectedRevision {
			return argocd.ErrChanged
		}
		if editKey != "" && argoConnectionEditKey(row) != editKey {
			return argocd.ErrChanged
		}
		target := argoTargetKey{
			ProjectID:     projectID,
			EnvironmentID: row.EnvironmentID,
		}
		active, err := q.HasTargetUnsettledArgoSync(
			ctx,
			db.HasTargetUnsettledArgoSyncParams(target),
		)
		if err != nil {
			return err
		}
		if active != 0 {
			return argocd.ErrChanged
		}
		if err := q.InvalidateReadyArgoSyncRequests(ctx, db.InvalidateReadyArgoSyncRequestsParams(target)); err != nil {
			return err
		}
		if _, err := q.DeleteArgoInstanceBinding(ctx, db.DeleteArgoInstanceBindingParams(target)); err != nil {
			return err
		}
		if err := q.DeleteArgoPackageConfig(ctx, db.DeleteArgoPackageConfigParams(target)); err != nil {
			return err
		}
		return q.DeleteArgoConnection(
			ctx,
			db.DeleteArgoConnectionParams(target),
		)
	})
}

func (r *Repository) ReadArgoApplication(
	ctx context.Context,
	projectID int64,
	refresh bool,
	environmentID ...int64,
) (argocd.Application, error) {
	return r.readArgoApplication(
		ctx,
		projectID,
		refresh,
		false,
		environmentID...)
}

func (r *Repository) readArgoApplication(
	ctx context.Context,
	projectID int64,
	refresh, includeTree bool,
	environmentID ...int64,
) (argocd.Application, error) {
	resolved, row, err := r.resolveArgoConnection(
		ctx,
		projectID,
		environmentID...)
	if err != nil {
		return argocd.Application{}, err
	}
	settings, err := r.argoReadSettings(ctx, row)
	if err != nil {
		return argocd.Application{}, err
	}
	client, err := argocd.NewClient(resolved.Config)
	if err != nil {
		return argocd.Application{}, err
	}
	defer client.Close()
	application, err := r.readBoundArgoApplication(
		ctx, client, row, settings, resolved.Grant, refresh,
	)
	if err != nil {
		return argocd.Application{}, err
	}
	if includeTree && len(application.Resources) != 0 {
		tree, treeErr := client.ReadResourceTree(ctx)
		if treeErr != nil || len(tree) == 0 {
			application.TreeIncomplete = true
		} else {
			// Verify the binding again and use the latest inventory for the roots.
			after, err := r.readBoundArgoApplication(
				ctx, client, row, settings, resolved.Grant, false,
			)
			if err != nil {
				return argocd.Application{}, err
			}
			if after.Identity != application.Identity ||
				after.Fingerprint != application.Fingerprint {
				return argocd.Application{}, argocd.ErrChanged
			}
			application = after
			tree.Attach(&application)
		}
	}
	if err := r.checkArgoReadTarget(ctx, row, settings, resolved.Grant.ID); err != nil {
		return argocd.Application{}, err
	}
	return application, nil
}

func (r *Repository) checkArgoReadTarget(
	ctx context.Context,
	row db.ArgocdConnection,
	settings db.ArgocdPackageConfig,
	grantID string,
) error {
	current, err := argoConnectionRow(
		ctx, r.Queries, row.ProjectID, row.EnvironmentID,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return argocd.ErrChanged
	}
	if err != nil {
		return err
	}
	currentSettings, err := r.argoReadSettings(ctx, current)
	if err != nil {
		return err
	}
	binding, err := r.Queries.GetArgoInstanceBinding(
		ctx, db.GetArgoInstanceBindingParams{
			ProjectID: row.ProjectID, EnvironmentID: row.EnvironmentID,
		},
	)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	if current != row || currentSettings != settings ||
		binding.GrantID != grantID {
		return argocd.ErrChanged
	}
	return nil
}

func (r *Repository) argoReadSettings(
	ctx context.Context, row db.ArgocdConnection,
) (db.ArgocdPackageConfig, error) {
	settings, err := r.Queries.GetArgoPackageConfig(
		ctx,
		db.GetArgoPackageConfigParams{
			ProjectID: row.ProjectID, EnvironmentID: row.EnvironmentID,
		},
	)
	if errors.Is(err, sql.ErrNoRows) {
		return db.ArgocdPackageConfig{}, nil
	}
	return settings, err
}

func (r *Repository) readBoundArgoApplication(
	ctx context.Context, client *argocd.Client, row db.ArgocdConnection,
	settings db.ArgocdPackageConfig, grant ArgoInstanceGrant, refresh bool,
) (argocd.Application, error) {
	if settings.ProjectID != 0 {
		app, err := r.readRefreshedPackageApplication(
			ctx,
			client,
			settings,
			refresh,
		)
		if err == nil && !argoGrantedIdentity(grant, app.Identity) {
			return argocd.Application{}, argocd.ErrChanged
		}
		return app, err
	}
	application, err := client.Get(ctx, refresh)
	if err != nil {
		return argocd.Application{}, err
	}
	identity, err := argoIdentity(row)
	if err != nil || application.Identity != identity {
		return argocd.Application{}, argocd.ErrChanged
	}
	return application, nil
}

func (r *Repository) readRefreshedPackageApplication(
	ctx context.Context,
	client *argocd.Client,
	settings db.ArgocdPackageConfig,
	refresh bool,
) (argocd.Application, error) {
	current, err := r.readPackageApplication(ctx, client, settings)
	if err != nil {
		return argocd.Application{}, err
	}
	if !refresh {
		return current.Application, nil
	}
	app, err := client.Get(ctx, refresh)
	if err != nil {
		return app, err
	}
	if app.UID != current.Checkpoint.UID ||
		app.Fingerprint != current.Checkpoint.Fingerprint {
		return app, argocd.ErrChanged
	}
	return app, nil
}

// swagger:model ArgoDashboard
type ArgoDashboard struct {
	ActiveDeploymentID int64               `json:"active_deployment_id"`
	Connection         *ArgoConnection     `json:"connection"`
	Application        *argocd.Application `json:"application"`
	ApplicationPending bool                `json:"-"`
	Connected          bool                `json:"connected"`
	Stale              bool                `json:"stale"`
	CanSync            bool                `json:"can_sync"`
	Message            string              `json:"message"`
	ObservedAt         int64               `json:"observed_at"`
	History            []ArgoSyncHistory   `json:"history"`
	Targets            []ArgoTarget        `json:"targets"`
}

type ArgoSyncHistory struct {
	ID              int64  `json:"id"`
	ReleaseID       int64  `json:"release_id"`
	ReleaseVersion  string `json:"release_version"`
	EnvironmentID   int64  `json:"environment_id"`
	EnvironmentName string `json:"environment_name"`
	Status          string `json:"status"`
}

func (r *Repository) ArgoDashboard(
	ctx context.Context,
	projectID int64,
	environmentID ...int64,
) (ArgoDashboard, error) {
	data := ArgoDashboard{Stale: true, History: []ArgoSyncHistory{}}
	var err error
	data.Targets, err = r.ArgoTargets(ctx, projectID)
	if err != nil {
		return data, err
	}
	connection, connectionErr := r.ArgoConnection(
		ctx,
		projectID,
		environmentID...)
	if connectionErr != nil && !errors.Is(connectionErr, sql.ErrNoRows) &&
		!errors.Is(connectionErr, ErrArgoTargetRequired) {
		return data, connectionErr
	}
	selected := connection.EnvironmentID
	if selected == 0 && len(environmentID) != 0 {
		selected = environmentID[0]
	}
	rows, err := r.Queries.ListArgoSyncDeployments(
		ctx,
		db.ListArgoSyncDeploymentsParams{
			ProjectID: projectID, EnvironmentID: selected,
		},
	)
	if err != nil {
		return data, err
	}
	for _, row := range rows {
		data.History = append(data.History, ArgoSyncHistory{
			ID: row.ID, ReleaseID: row.ReleaseID, EnvironmentID: row.EnvironmentID, Status: row.Status,
			ReleaseVersion: row.ReleaseVersion, EnvironmentName: row.EnvironmentName})
	}
	if connectionErr != nil {
		return data, nil
	}
	data.Connection = &connection
	data.ActiveDeploymentID = activeArgoDeployment(
		rows,
		connection.EnvironmentID,
	)
	packageMode := connection.SourceMode == "package"
	if packageMode {
		unsettled, err := r.Queries.HasTargetUnsettledArgoSync(
			ctx,
			db.HasTargetUnsettledArgoSyncParams{
				ProjectID: projectID, EnvironmentID: connection.EnvironmentID,
			},
		)
		if err != nil {
			return data, err
		}
		data.CanSync = unsettled == 0
	}
	r.readArgoDashboardApplication(ctx, &data, true)
	return data, nil
}

// ArgoTargetStatus reads a single target without loading deployment history.
func (r *Repository) ArgoTargetStatus(
	ctx context.Context, projectID, environmentID int64,
) ArgoDashboard {
	data := ArgoDashboard{Stale: true}
	connection, err := r.ArgoConnection(ctx, projectID, environmentID)
	if err != nil {
		return data
	}
	data.Connection = &connection
	r.readArgoDashboardApplication(ctx, &data, false)
	return data
}

func (r *Repository) readArgoDashboardApplication(
	ctx context.Context, data *ArgoDashboard, includeTree bool,
) {
	connection := data.Connection
	packageMode := connection.SourceMode == "package"
	app, err := r.readArgoApplication(
		ctx,
		connection.ProjectID,
		false,
		includeTree,
		connection.EnvironmentID,
	)
	if err != nil {
		if packageMode && errors.Is(err, argocd.ErrMissing) {
			data.ApplicationPending = connection.Application.UID == ""
			data.Message = "Application settings are saved. Prepare a package and deploy it to create the ArgoCD Application."
			return
		}
		data.Message = "Cannot read the linked Application. Synchronization and health are unknown."
		data.CanSync = false
		if errors.Is(err, argocd.ErrChanged) {
			data.Message = "The Application or destination changed. Confirm the project connection before syncing."
		}
		return
	}
	updateArgoDashboard(data, app, packageMode)
}

func activeArgoDeployment(
	rows []db.ListArgoSyncDeploymentsRow,
	environmentID int64,
) int64 {
	for _, row := range rows {
		if row.EnvironmentID == environmentID && slices.Contains(
			[]string{"pending", "running", "queued", "pending_approval"},
			row.Status,
		) {
			return row.ID
		}
	}
	return 0
}

func updateArgoDashboard(
	data *ArgoDashboard,
	app argocd.Application,
	packageMode bool,
) {
	data.Connected = true
	data.ObservedAt = time.Now().Unix()
	data.Stale = argoObservationStale(app.ReconciledAt)
	_, planErr := app.Snapshot()
	if packageMode {
		data.CanSync = data.CanSync && app.ActiveOperation == ""
	} else {
		data.CanSync = planErr == nil && !data.Stale
	}
	if data.Stale {
		app.Sync, app.Health = "Unknown", "Unknown"
		for i := range app.Resources {
			app.Resources[i].Sync, app.Resources[i].Health = "Unknown", "Unknown"
			clearChildStatus(app.Resources[i].Children)
		}
		data.Message = "ArgoCD observations are stale. Synchronization and health are unknown."
	} else if planErr != nil {
		data.Message = "Manual sync is unavailable while another operation runs, the source is unresolved, or automation prevents a pinned revision."
	}
	data.Application = &app
}

func clearChildStatus(children []argocd.ResourceChild) {
	for i := range children {
		children[i].Health = "Unknown"
		children[i].Ready, children[i].Status = "", ""
		clearChildStatus(children[i].Children)
	}
}

func argoObservationStale(at time.Time) bool {
	age := time.Since(at)
	return at.IsZero() || age > 5*time.Minute || age < -time.Minute
}
