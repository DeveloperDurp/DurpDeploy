package repository

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"strings"

	"durpdeploy/internal/argocd"
	"durpdeploy/internal/db"
)

type argoResolvedConnection struct {
	argocd.Config
	Grant    ArgoInstanceGrant
	editKey  string
	newGrant *argoPreparedGrant
}

// The encrypted configuration changes on each save, even if a target is
// removed and recreated with the same revision.
func argoConnectionEditKey(row db.ArgocdConnection) string {
	digest := sha256.Sum256([]byte(row.ConfigCiphertext))
	return hex.EncodeToString(digest[:])
}

func (r *Repository) matchBoundArgoGrant(
	ctx context.Context,
	projectID, environmentID, revision int64,
	input ArgoNewTargetInput,
) (argoResolvedConnection, error) {
	resolved, row, err := r.resolveArgoConnection(
		ctx, projectID, environmentID,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return argoResolvedConnection{}, argocd.ErrChanged
	}
	if err != nil {
		return argoResolvedConnection{}, err
	}
	if row.Revision != revision || argoConnectionEditKey(row) != input.EditKey {
		return argoResolvedConnection{}, argocd.ErrChanged
	}
	resolved.editKey = input.EditKey
	if input.Application.Namespace == "" {
		input.Application.Namespace = argocd.DefaultApplicationNamespace
	}
	input.ProjectForm, input.EditKey = false, ""
	saved := resolved.Grant.TargetInput()
	exact := input == saved
	input.Application.Destination.Name = strings.TrimSpace(
		input.Application.Destination.Name,
	)
	if resolved.Grant.ID == "" || (!exact && input != saved) {
		return argoResolvedConnection{}, nil
	}
	return resolved, nil
}

func (r *Repository) resolveArgoSetupTarget(
	ctx context.Context, projectID, environmentID, revision int64,
	config argocd.Config, grantID string, target *ArgoNewTargetInput,
) (argoResolvedConnection, error) {
	if target == nil {
		return r.resolveArgoTargetInput(
			ctx, projectID, environmentID, config, grantID,
		)
	}
	if config != (argocd.Config{}) || grantID != "" {
		return argoResolvedConnection{}, argocd.ErrInvalid
	}
	if target.InstanceID == "" || target.CredentialID == "" {
		return argoResolvedConnection{}, &argocd.FieldError{
			Field: "instance_id", Message: "Select an ArgoCD instance and credential.",
		}
	}
	if target.Application.Destination.Server != "" {
		return argoResolvedConnection{}, argocd.ErrInvalid
	}
	if target.ProjectForm && revision > 0 {
		resolved, err := r.matchBoundArgoGrant(
			ctx,
			projectID,
			environmentID,
			revision,
			*target,
		)
		if err != nil || resolved.Grant.ID != "" {
			return resolved, err
		}
	}
	draft, err := r.prepareArgoInstanceGrant(
		ctx, target.InstanceID, ArgoInstanceGrantInput{
			ProjectID: projectID, EnvironmentID: environmentID,
			CredentialID: target.CredentialID, Application: target.Application,
		},
	)
	if err != nil {
		return argoResolvedConnection{}, err
	}
	credential, err := r.Queries.GetArgoInstanceCredential(
		ctx,
		target.CredentialID,
	)
	if err != nil {
		return argoResolvedConnection{}, err
	}
	if credential.TokenCiphertext != draft.checkedCiphertext {
		return argoResolvedConnection{}, ErrArgoInstanceCredentialChanged
	}
	config, err = r.argoConfigForGrant(ctx, r.Queries, draft.grant, credential)
	if err != nil {
		return argoResolvedConnection{}, err
	}
	return argoResolvedConnection{
		Config: config, Grant: draft.grant, newGrant: &draft, editKey: target.EditKey,
	}, nil
}

func (r *Repository) sealArgoTarget(
	resolved argoResolvedConnection,
) (string, error) {
	if resolved.Grant.ID != "" {
		// Plans use the ciphertext as an opaque connection incarnation.
		// The current credentials live in the catalog for bound targets.
		return r.encryptArgoConfig(argocd.Config{})
	}
	return r.encryptArgoConfig(resolved.Config)
}

// DiscoverArgoInstanceApplication reads only the Application in the grant.
// A shared token may have access to other Applications on the same instance.
func (r *Repository) DiscoverArgoInstanceApplication(
	ctx context.Context,
	projectID, environmentID int64,
	grantID string,
) ([]argocd.Application, error) {
	resolved, err := r.resolveArgoTargetInput(
		ctx, projectID, environmentID, argocd.Config{}, grantID,
	)
	if err != nil {
		return nil, err
	}
	client, err := argocd.NewClient(resolved.Config)
	if err != nil {
		return nil, err
	}
	defer client.Close()
	app, err := client.Get(ctx, false)
	if err != nil {
		return nil, err
	}
	if !argoGrantedIdentity(resolved.Grant, app.Identity) {
		return nil, ErrArgoInstanceAccess
	}
	if _, err := r.Queries.GetArgoInstanceGrant(ctx, grantID); err != nil {
		return nil, ErrArgoInstanceAccess
	}
	return []argocd.Application{app}, nil
}

func (r *Repository) argoConnectionConfig(
	ctx context.Context,
	q *db.Queries,
	row db.ArgocdConnection,
) (argoResolvedConnection, error) {
	target := db.GetArgoInstanceBindingParams{
		ProjectID: row.ProjectID, EnvironmentID: row.EnvironmentID,
	}
	binding, err := q.GetArgoInstanceBinding(ctx, target)
	if errors.Is(err, sql.ErrNoRows) {
		config, err := r.decryptArgoConfig(row.ConfigCiphertext)
		return argoResolvedConnection{Config: config}, err
	}
	if err != nil {
		return argoResolvedConnection{}, err
	}
	grant, config, err := r.argoInstanceGrantConfig(
		ctx, q, row.ProjectID, row.EnvironmentID, binding.GrantID,
	)
	if err != nil {
		return argoResolvedConnection{}, err
	}
	identity, err := argoIdentity(row)
	if err != nil || !argoGrantedIdentity(grant, identity) {
		return argoResolvedConnection{}, argocd.ErrChanged
	}
	return argoResolvedConnection{Config: config, Grant: grant}, nil
}

func argoGrantedIdentity(
	grant ArgoInstanceGrant,
	identity argocd.Identity,
) bool {
	identity.UID = ""
	return grant.ID == "" || grant.Application == identity
}

func (r *Repository) resolveArgoTargetInput(
	ctx context.Context,
	projectID, environmentID int64,
	config argocd.Config,
	grantID string,
) (argoResolvedConnection, error) {
	if config.CertificatePin != "" {
		return argoResolvedConnection{}, argocd.ErrInvalid
	}
	if grantID == "" {
		binding, err := r.Queries.GetArgoInstanceBinding(
			ctx, db.GetArgoInstanceBindingParams{
				ProjectID: projectID, EnvironmentID: environmentID,
			},
		)
		if err == nil {
			return r.reuseArgoGrant(ctx, binding, config)
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return argoResolvedConnection{}, err
		}
		config, err = r.resolveArgoConfig(
			ctx,
			projectID,
			config,
			environmentID,
		)
		return argoResolvedConnection{Config: config}, err
	}
	if config != (argocd.Config{}) {
		return argoResolvedConnection{}, argocd.ErrInvalid
	}
	grant, config, err := r.argoInstanceGrantConfig(
		ctx, r.Queries, projectID, environmentID, grantID,
	)
	return argoResolvedConnection{Config: config, Grant: grant}, err
}

func (r *Repository) reuseArgoGrant(
	ctx context.Context, binding db.ArgocdInstanceBinding, input argocd.Config,
) (argoResolvedConnection, error) {
	if input.Token != "" {
		return argoResolvedConnection{}, ErrArgoInstanceAccess
	}
	resolved, row, err := r.resolveArgoConnection(
		ctx, binding.ProjectID, binding.EnvironmentID,
	)
	if err != nil {
		return argoResolvedConnection{}, err
	}
	input.CertificatePin = resolved.CertificatePin
	if row.ConfigCiphertext == "" || resolved.Grant.ID != binding.GrantID ||
		normalizeArgoConfig(input).Key() != resolved.Key() {
		return argoResolvedConnection{}, ErrArgoInstanceAccess
	}
	resolved.editKey = argoConnectionEditKey(row)
	return resolved, nil
}

func requireUnboundArgoTarget(
	ctx context.Context,
	q *db.Queries,
	projectID, environmentID int64,
) error {
	_, err := q.GetArgoInstanceBinding(ctx, db.GetArgoInstanceBindingParams{
		ProjectID: projectID, EnvironmentID: environmentID,
	})
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return nil
	case err != nil:
		return err
	default:
		return ErrArgoInstanceAccess
	}
}

func (r *Repository) saveArgoInstanceBinding(
	ctx context.Context,
	q *db.Queries,
	projectID, environmentID int64,
	grantID string,
	identity argocd.Identity,
) error {
	if grantID == "" {
		return requireUnboundArgoTarget(ctx, q, projectID, environmentID)
	}
	grant, _, err := r.argoInstanceGrantConfig(
		ctx, q, projectID, environmentID, grantID,
	)
	if err != nil {
		return err
	}
	if !argoGrantedIdentity(grant, identity) {
		return ErrArgoInstanceAccess
	}
	if _, err := q.DeleteArgoInstanceBinding(ctx, db.DeleteArgoInstanceBindingParams{
		ProjectID: projectID, EnvironmentID: environmentID,
	}); err != nil {
		return err
	}
	return q.CreateArgoInstanceBinding(ctx, db.CreateArgoInstanceBindingParams{
		ProjectID: projectID, EnvironmentID: environmentID, GrantID: grantID,
	})
}
