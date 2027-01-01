package argocd

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strings"
)

const managedOwnerAnnotation = "durpdeploy.io/owner"
const managedOperationAnnotation = "durpdeploy.io/configuration"
const failOnSharedResource = "FailOnSharedResource=true"

// ManagedDefinition has no workload content or credentials.
type ManagedDefinition struct {
	AllResourceKinds       bool                     `json:"all_resource_kinds,omitempty"`
	ManifestSHA256         string                   `json:"manifest_sha256"`
	Owner                  string                   `json:"owner"`
	RepositoryURL          string                   `json:"repository_url"`
	Chart                  string                   `json:"chart"`
	Version                string                   `json:"version"`
	Destination            Destination              `json:"destination"`
	AppProject             *ManagedAppProject       `json:"app_project,omitempty"`
	AppProjectUpdate       *ManagedAppProjectUpdate `json:"app_project_update,omitempty"`
	ReplacesUID            string                   `json:"replaces_uid,omitempty"`
	Preflight              bool                     `json:"preflight,omitempty"`
	AppProjectReadRequired bool                     `json:"app_project_read_required,omitempty"`
	Warnings               []string                 `json:"prerequisite_warnings,omitempty"`
	NamespaceServer        string                   `json:"namespace_server,omitempty"`
	NamespaceScope         string                   `json:"namespace_scope,omitempty"`
}

type ManagedCheckpoint struct {
	Destination Destination `json:"destination"`
	UID         string      `json:"uid"`
	Fingerprint string      `json:"fingerprint"`
}

type ManagedApplication struct {
	Application Application
	Checkpoint  ManagedCheckpoint
	Owner       string
	wire        applicationWire
}

func (a ManagedApplication) ConfigurationOperation() string {
	return a.wire.Metadata.Annotations[managedOperationAnnotation]
}

// ManagedCreateOperation distinguishes an Application create from AppProject setup.
func ManagedCreateOperation(operation, credentialHash string) string {
	proof := hmac.New(sha256.New, []byte(credentialHash))
	_, _ = proof.Write([]byte("durpdeploy/application-create\x00" + operation))
	return operation + "." + hex.EncodeToString(proof.Sum(nil))
}

func (a ManagedApplication) MatchesCreateOperation(
	operation, credentialHash string,
) bool {
	return hmac.Equal(
		[]byte(a.ConfigurationOperation()),
		[]byte(ManagedCreateOperation(operation, credentialHash)),
	)
}

func ManagedReleaseName(owner string) string {
	return "dd-" + Digest([]byte(owner))[:24]
}

func (c *Client) ManagedSpec(definition ManagedDefinition) ([]byte, error) {
	if !validNamespace(definition.Destination.Namespace) ||
		(definition.Destination.Server == "") == (definition.Destination.Name == "") ||
		!validName(definition.Chart, 53) || definition.Owner == "" ||
		!strings.HasPrefix(
			definition.Version,
			"0.0.0-sha",
		) || len(definition.Version) != 73 {
		return nil, ErrInvalid
	}
	endpoint, err := url.Parse(definition.RepositoryURL)
	if err != nil || endpoint.Scheme != "https" || endpoint.Hostname() == "" ||
		endpoint.User != nil ||
		endpoint.RawQuery != "" ||
		endpoint.Fragment != "" {
		return nil, ErrInvalid
	}
	destination := map[string]string{
		"namespace": definition.Destination.Namespace,
	}
	if definition.Destination.Server != "" {
		destination["server"] = definition.Destination.Server
	} else {
		destination["name"] = definition.Destination.Name
	}
	return json.Marshal(map[string]any{
		"project":     c.config.Project,
		"destination": destination,
		"source": map[string]any{
			"repoURL":        definition.RepositoryURL,
			"chart":          definition.Chart,
			"targetRevision": definition.Version,
			"helm": map[string]string{
				"releaseName": ManagedReleaseName(definition.Owner),
			},
		},
		"syncPolicy": map[string]any{
			"automated":   map[string]bool{"enabled": false},
			"syncOptions": []string{failOnSharedResource},
		},
	})
}

func (c *Client) ReadManaged(ctx context.Context) (ManagedApplication, error) {
	var result ManagedApplication
	if err := c.request(ctx, http.MethodGet, "", url.Values{}, nil, &result.wire); err != nil {
		return result, err
	}
	app, err := c.project(result.wire)
	if err != nil {
		return result, err
	}
	result.Application = app
	result.Checkpoint = ManagedCheckpoint{
		UID:         app.UID,
		Fingerprint: app.Fingerprint,
		Destination: app.Destination,
	}
	result.Owner = result.wire.Metadata.Annotations[managedOwnerAnnotation]
	return result, nil
}

func (c *Client) ManagedMatches(
	current ManagedApplication,
	definition ManagedDefinition,
) bool {
	spec, err := c.ManagedSpec(definition)
	if err != nil {
		return false
	}
	fingerprint, err := specFingerprint(spec)
	return err == nil && current.Owner == definition.Owner &&
		current.Checkpoint.Fingerprint == fingerprint &&
		len(current.wire.Metadata.Finalizers) == 0
}

// WriteManaged uses a fresh resourceVersion and never upserts another Application.
// Its caller durably claims write intent before calling this method.
func (c *Client) WriteManaged(
	ctx context.Context,
	definition ManagedDefinition,
	current *ManagedApplication,
	operation string,
) (ManagedApplication, error) {
	var result ManagedApplication
	spec, err := c.ManagedSpec(definition)
	if err != nil {
		return result, err
	}
	wire := applicationWire{}
	wire.Metadata.Name = c.config.Application
	wire.Metadata.Namespace = c.config.AppNamespace
	if current != nil {
		if current.wire.Metadata.ResourceVersion == "" {
			return result, ErrChanged
		}
		if current.Owner != definition.Owner ||
			current.Application.ActiveOperation != "" ||
			len(current.wire.Metadata.Finalizers) != 0 {
			return result, ErrChanged
		}
		wire.Metadata = current.wire.Metadata
	}
	if wire.Metadata.Annotations == nil {
		wire.Metadata.Annotations = map[string]string{}
	}
	wire.Metadata.Annotations[managedOwnerAnnotation] = definition.Owner
	wire.Metadata.Annotations[managedOperationAnnotation] = operation
	wire.Spec = spec
	u, _ := url.Parse(c.config.URL)
	u = u.JoinPath("api", "v1", "applications")
	method := http.MethodPost
	if current != nil {
		method = http.MethodPut
		u = u.JoinPath(c.config.Application)
	}
	u.RawQuery = url.Values{
		"project":      {c.config.Project},
		"appNamespace": {c.config.AppNamespace},
		"validate":     {"true"},
	}.Encode()
	body := map[string]any{
		"apiVersion": "argoproj.io/v1alpha1",
		"kind":       "Application",
		"metadata":   wire.Metadata,
		"spec":       wire.Spec,
	}
	if err := c.requestURL(ctx, method, u, body, &result.wire); err != nil {
		return result, err
	}
	app, err := c.project(result.wire)
	if err != nil {
		return result, err
	}
	result.Application = app
	result.Owner = result.wire.Metadata.Annotations[managedOwnerAnnotation]
	result.Checkpoint = ManagedCheckpoint{
		UID:         app.UID,
		Fingerprint: app.Fingerprint,
		Destination: app.Destination,
	}
	if !c.ManagedMatches(result, definition) ||
		(current != nil && result.Application.UID != current.Application.UID) {
		return result, ErrChanged
	}
	return result, nil
}

type ManagedRepository struct {
	URL        string `json:"repo"`
	Project    string `json:"project"`
	Type       string `json:"type"`
	Name       string `json:"name"`
	Username   string `json:"username"`
	Password   string `json:"password,omitempty"`
	ForceBasic bool   `json:"forceHttpBasicAuth"`
	Insecure   bool   `json:"insecure"`
	OCI        bool   `json:"enableOCI"`
	Inherited  bool   `json:"inheritedCreds"`
	Proxy      string `json:"proxy"`
	NoProxy    string `json:"noProxy"`
}

func (c *Client) repositoryURL(repositoryURL string, item bool) *url.URL {
	u, _ := url.Parse(c.config.URL)
	u = u.JoinPath("api", "v1", "repositories")
	if item {
		escaped := u.EscapedPath() + "/" + url.PathEscape(repositoryURL)
		u.Path += "/" + repositoryURL
		u.RawPath = escaped
	}
	u.RawQuery = url.Values{"appProject": {c.config.Project}}.Encode()
	return u
}

func (c *Client) ReadManagedRepository(
	ctx context.Context,
	repositoryURL, username string,
) error {
	var repo ManagedRepository
	err := c.requestURL(
		ctx,
		http.MethodGet,
		c.repositoryURL(repositoryURL, true),
		nil,
		&repo,
	)
	if errors.Is(err, ErrDenied) || err == ErrUnavailable {
		return c.findManagedRepository(ctx, repositoryURL, username)
	}
	if err != nil {
		return err
	}
	return c.checkManagedRepository(repo, repositoryURL, username)
}

func (c *Client) findManagedRepository(
	ctx context.Context,
	repositoryURL, username string,
) error {
	// Stock ArgoCD can return PermissionDenied for an absent repository or an
	// unknown error if the same URL is visible under a different AppProject.
	// A filtered list proves absence only after checking the exact get permission.
	if err := c.RequirePermission(ctx, c.repositoryPermission("get", repositoryURL)); err != nil {
		return err
	}
	var list struct {
		Items json.RawMessage `json:"items"`
	}
	if err := c.requestURL(ctx, http.MethodGet, c.repositoryURL(repositoryURL, false), nil, &list); err != nil {
		if errors.Is(err, ErrMissing) {
			return ErrPermissionUnverified
		}
		return err
	}
	var repositories []ManagedRepository
	if len(list.Items) == 0 ||
		json.Unmarshal(list.Items, &repositories) != nil {
		return ErrPermissionUnverified
	}
	found := false
	for _, repo := range repositories {
		if repo.URL != repositoryURL || repo.Project != c.config.Project {
			continue
		}
		if found ||
			c.checkManagedRepository(repo, repositoryURL, username) != nil {
			return ErrChanged
		}
		found = true
	}
	if !found {
		// RBAC can change while listing. Recheck that the scope is still visible.
		if err := c.RequirePermission(ctx, c.repositoryPermission("get", repositoryURL)); err != nil {
			return err
		}
		return ErrMissing
	}
	return nil
}

func (c *Client) checkManagedRepository(
	repo ManagedRepository,
	repositoryURL, username string,
) error {
	// Older ArgoCD versions sanitize the username. The exact repository name,
	// owner project, private URL and security settings are still visible.
	if repo.URL != repositoryURL || repo.Project != c.config.Project ||
		repo.Type != "helm" || repo.Name != username ||
		(repo.Username != "" && repo.Username != username) ||
		!repo.ForceBasic || repo.Insecure || repo.OCI || repo.Inherited ||
		repo.Proxy != "" || repo.NoProxy != "" {
		return ErrChanged
	}
	return nil
}

func (c *Client) repositoryPermission(action, repositoryURL string) Permission {
	return Permission{
		"repositories",
		action,
		c.config.Project + "/" + repositoryURL,
	}
}

var ErrHelmIndex = errors.New(
	"ArgoCD could not read the private Helm index. Check repo-server network access, TLS trust, and repository credentials",
)

// CheckManagedRepositoryIndex uses the repository's stored credentials from
// repo-server. It can check an existing index without releasing a new chart.
func (c *Client) CheckManagedRepositoryIndex(
	ctx context.Context,
	repositoryURL string,
) error {
	u := c.repositoryURL(repositoryURL, true)
	u.RawPath = u.EscapedPath() + "/helmcharts"
	u.Path += "/helmcharts"
	var result json.RawMessage
	err := c.requestURL(ctx, http.MethodGet, u, nil, &result)
	switch {
	case errors.Is(err, ErrMissing):
		return ErrPermissionUnverified
	case err == nil, errors.Is(err, ErrCertificate), ctx.Err() != nil:
		return err
	case errors.Is(err, ErrDenied):
		return &PermissionError{c.repositoryPermission("get", repositoryURL)}
	default:
		return ErrHelmIndex
	}
}

func (c *Client) CreateManagedRepository(
	ctx context.Context,
	repositoryURL, username, password string,
) error {
	repo := ManagedRepository{
		URL:        repositoryURL,
		Project:    c.config.Project,
		Type:       "helm",
		Name:       username,
		Username:   username,
		Password:   password,
		ForceBasic: true,
	}
	var out ManagedRepository
	if err := c.requestURL(
		ctx,
		http.MethodPost,
		c.repositoryURL(repositoryURL, false),
		repo,
		&out,
	); err != nil {
		return err
	}
	// Stock CreateRepository acknowledges the URL, type, and name only.
	if out.URL != repositoryURL || out.Type != "helm" || out.Name != username {
		return ErrChanged
	}
	if err := c.ReadManagedRepository(ctx, repositoryURL, username); err != nil {
		// The POST already succeeded. Observe the creation if read-back fails.
		return ErrUnavailable
	}
	return nil
}
