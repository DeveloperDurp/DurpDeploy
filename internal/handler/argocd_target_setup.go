package handler

import (
	"net/http"
	"slices"

	"durpdeploy/internal/argocd"
	"durpdeploy/internal/auth"
	"durpdeploy/internal/db"
	"durpdeploy/internal/repository"
	"durpdeploy/views/pages"
)

func projectArgoNewTarget(r *http.Request) *repository.ArgoNewTargetInput {
	if r.PostFormValue("target_mode") != "new" {
		return nil
	}
	return &repository.ArgoNewTargetInput{
		InstanceID:   r.PostFormValue("instance_id"),
		CredentialID: r.PostFormValue("credential_id"),
		ProjectForm:  true,
		EditKey:      r.PostFormValue("connection_key"),
		Application: argocd.Identity{
			Project:   r.PostFormValue("app_project"),
			Name:      r.PostFormValue("app_name"),
			Namespace: r.PostFormValue("app_namespace"),
			Destination: argocd.Destination{
				Name:      r.PostFormValue("destination_name"),
				Namespace: r.PostFormValue("destination_namespace"),
			},
		},
	}
}

func (h *ArgoHandler) projectArgoTargetSetup(
	r *http.Request, saved repository.ArgoConnection,
	grants []repository.ArgoInstanceGrant, problem error,
) (pages.ProjectArgoTargetSetup, error) {
	var setup pages.ProjectArgoTargetSetup
	ctx := r.Context()
	if auth.RoleFromContext(ctx) != "admin" || !auth.CanAuthor(ctx) {
		return setup, nil
	}
	setup.Draft = projectArgoNewTarget(r)
	if problem != nil && setup.Draft != nil {
		_, setup.Feedback = argoInstanceFeedback("grant", problem)
	}
	catalog, err := h.repo.ArgoInstances(ctx)
	if err != nil {
		return setup, err
	}
	setup.Catalog = catalog
	var current repository.ArgoNewTargetInput
	for _, grant := range grants {
		if grant.ID == saved.GrantID {
			current = grant.TargetInput()
			break
		}
	}
	if setup.Draft == nil && len(catalog) > 0 {
		if current.InstanceID == "" {
			current.Application = saved.Application
			current.Application.Destination = argocd.Destination{
				Namespace: saved.Application.Destination.Namespace,
			}
		}
		setup.Draft = &current
	}
	if setup.Draft != nil && current.InstanceID != "" {
		setup.KeepCluster = setup.Draft.InstanceID == current.InstanceID &&
			setup.Draft.CredentialID == current.CredentialID &&
			setup.Draft.Application.Destination.Name == current.Application.Destination.Name
	}
	return setup, nil
}

func (h *ArgoHandler) TargetOptions(w http.ResponseWriter, r *http.Request) {
	if _, ok := h.project(w, r); !ok {
		return
	}
	ctx := r.Context()
	query := r.URL.Query()
	instanceID := query.Get("instance_id")
	credentialID := query.Get("credential_id")
	var credentials []db.ArgocdInstanceCredential
	var clusters []string
	var message string
	if instanceID != "" {
		var err error
		credentials, err = h.repo.Queries.ListArgoInstanceCredentials(
			ctx,
			instanceID,
		)
		if err != nil {
			http.Error(w, "Cannot read ArgoCD credentials", 500)
			return
		}
	}
	switch {
	case len(credentials) == 1:
		credentialID = credentials[0].ID
	case !slices.ContainsFunc(credentials, func(c db.ArgocdInstanceCredential) bool {
		return c.ID == credentialID
	}):
		credentialID = ""
	}
	if credentialID != "" {
		var err error
		clusters, err = h.repo.ArgoInstanceClusterNames(
			ctx,
			instanceID,
			credentialID,
		)
		if err != nil {
			_, message = ArgoInstanceError(err)
		} else if len(clusters) == 0 {
			message = "No clusters available. Check the ArgoCD token's clusters get permission."
		}
	}
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	options := pages.ArgoProjectTargetOptions(
		r.URL.Path,
		credentials,
		credentialID,
		clusters,
		query.Get("destination_name"),
		message,
		query.Get("keep_cluster") == "1",
	)
	if err := options.Render(ctx, w); err != nil {
		http.Error(w, "Cannot render target options", 500)
	}
}
