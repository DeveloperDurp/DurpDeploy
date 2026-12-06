// Package argocd connects projects to existing ArgoCD Applications.
package argocd

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"io"
	"net"
	"net/http"
	"net/url"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"

	"durpdeploy/internal/artifact"
)

var (
	ErrInvalid     = errors.New("invalid ArgoCD connection settings")
	ErrUnavailable = errors.New(
		"cannot read ArgoCD; check network access, TLS trust, and response limits",
	)
	ErrDenied = errors.New(
		"Application not found or not readable; check its name, ArgoCD project, resource namespace, and token permissions",
	)
	ErrMissing     = errors.New("ArgoCD resource does not exist")
	ErrCertificate = errors.New(
		"ArgoCD certificate could not be verified; check the custom CA certificate and server name",
	)
	ErrChanged = errors.New(
		"ArgoCD Application identity, destination, source, or operation changed; reload before trying again",
	)
	ErrPolicy = errors.New(
		"ArgoCD policy prevents this sync; check automation and scoped sync permissions",
	)
	dnsLabel    = regexp.MustCompile(`^[a-z0-9]([-a-z0-9]*[a-z0-9])?$`)
	gitRevision = regexp.MustCompile(`^([0-9a-f]{40}|[0-9a-f]{64})$`)
)

const maxResponse = 4 << 20

type rejection struct{ cause error }

func (r *rejection) Error() string { return r.cause.Error() }
func (r *rejection) Unwrap() error { return r.cause }

// IsRejected distinguishes an API rejection from a lost acceptance response.
func IsRejected(err error) bool {
	var rejected *rejection
	return errors.As(err, &rejected)
}

type Config struct {
	URL          string `json:"url"`
	Project      string `json:"project"`
	AppNamespace string `json:"app_namespace"`
	Application  string `json:"application"`
	CA           string `json:"ca"`
	Token        string `json:"token"`
	// swagger:ignore
	CertificatePin string `json:"certificate_pin,omitempty"`
	namedCluster   Destination
}

// WithNamedCluster carries the grant's resolved destination for live reads.
// The grant and snapshots persist the destination separately from credentials.
func (c Config) WithNamedCluster(name, server string) Config {
	c.namedCluster = Destination{Name: name, Server: server}
	return c
}

// Validate permits private ArgoCD services and uses the package transport's
// destination checks again at dial time to prevent DNS rebinding.
func (c Config) Validate() error {
	u, err := url.Parse(c.URL)
	if err != nil || u.Scheme != "https" || u.Hostname() == "" ||
		u.User != nil || u.RawQuery != "" || u.Fragment != "" ||
		u.Opaque != "" || u.RawPath != "" || len(c.URL) > 2048 ||
		strings.ContainsAny(u.Path, "\\\x00\r\n") ||
		path.Clean("/"+u.Path) != "/"+strings.Trim(u.Path, "/") {
		return ErrInvalid
	}
	if port := u.Port(); port != "" {
		n, err := strconv.Atoi(port)
		if err != nil || n < 1 || n > 65535 {
			return ErrInvalid
		}
	}
	if ip := net.ParseIP(u.Hostname()); ip != nil &&
		!artifact.AllowedDestinationIP(ip) {
		return ErrInvalid
	}
	if strings.EqualFold(u.Hostname(), "localhost") ||
		strings.HasSuffix(strings.ToLower(u.Hostname()), ".localhost") ||
		!validName(c.Project, 253) || !validNamespace(c.AppNamespace) ||
		(c.Application != "" && !validName(c.Application, 253)) ||
		len(c.Token) == 0 || len(c.Token) > 16*1024 || len(c.CA) > 128*1024 {
		return ErrInvalid
	}
	for _, char := range c.Token {
		if char < 33 || char > 126 {
			return ErrInvalid
		}
	}
	if c.CertificatePin != "" &&
		(c.CA != "" || !validCertificatePin(c.CertificatePin)) {
		return ErrInvalid
	}
	return nil
}

func validName(value string, limit int) bool {
	if len(value) == 0 || len(value) > limit {
		return false
	}
	for _, label := range strings.Split(value, ".") {
		if len(label) > 63 || !dnsLabel.MatchString(label) {
			return false
		}
	}
	return true
}

func validNamespace(value string) bool {
	return validName(value, 63) && !strings.Contains(value, ".")
}

// Key binds credentials and accepted operations to one endpoint and TLS trust.
// Token replacement does not change the identity of the connection.
func (c Config) Key() string {
	c.Token = ""
	encoded, _ := json.Marshal(c)
	sum := sha256.Sum256(encoded)
	return hex.EncodeToString(sum[:])
}

type Client struct {
	config Config
	HTTP   *http.Client
}

func NewClient(config Config) (*Client, error) {
	if err := config.Validate(); err != nil {
		return nil, err
	}
	transport := artifact.NewTransport()
	transport.TLSClientConfig = &tls.Config{MinVersion: tls.VersionTLS12}
	if config.CertificatePin != "" {
		transport.TLSClientConfig = pinnedCertificateTLS(config.CertificatePin)
	}
	if config.CA != "" {
		remaining := []byte(config.CA)
		for len(bytes.TrimSpace(remaining)) != 0 {
			remaining = bytes.TrimSpace(remaining)
			if !bytes.HasPrefix(
				remaining,
				[]byte("-----BEGIN CERTIFICATE-----"),
			) {
				return nil, ErrInvalid
			}
			block, rest := pem.Decode(remaining)
			if block == nil || block.Type != "CERTIFICATE" ||
				len(block.Headers) != 0 {
				return nil, ErrInvalid
			}
			if _, err := x509.ParseCertificate(block.Bytes); err != nil {
				return nil, ErrInvalid
			}
			remaining = rest
		}
		pool, err := x509.SystemCertPool()
		if err != nil {
			pool = x509.NewCertPool()
		}
		if !pool.AppendCertsFromPEM([]byte(config.CA)) {
			return nil, ErrInvalid
		}
		transport.TLSClientConfig.RootCAs = pool
	}
	return &Client{config: config, HTTP: &http.Client{
		Transport: transport, Timeout: 15 * time.Second,
		CheckRedirect: func(_ *http.Request, _ []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}}, nil
}

func (c *Client) Close() { c.HTTP.CloseIdleConnections() }

func (c *Client) request(
	ctx context.Context,
	method, suffix string,
	query url.Values,
	body, out any,
) error {
	u, _ := url.Parse(c.config.URL)
	u = u.JoinPath("api", "v1", "applications")
	if c.config.Application != "" {
		u = u.JoinPath(c.config.Application)
	}
	if suffix != "" {
		u = u.JoinPath(suffix)
	}
	query.Set("appNamespace", c.config.AppNamespace)
	query.Set("project", c.config.Project)
	u.RawQuery = query.Encode()
	return c.requestURL(ctx, method, u, body, out)
}

func (c *Client) requestURL(
	ctx context.Context,
	method string,
	u *url.URL,
	body, out any,
) error {
	var data []byte
	if body != nil {
		var err error
		data, err = json.Marshal(body)
		if err != nil {
			return ErrInvalid
		}
	}
	req, err := http.NewRequestWithContext(
		ctx,
		method,
		u.String(),
		bytes.NewReader(data),
	)
	if err != nil {
		return ErrInvalid
	}
	req.Header.Set("Authorization", "Bearer "+c.config.Token)
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	response, err := c.HTTP.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if errors.Is(err, context.DeadlineExceeded) {
			return errors.Join(ErrUnavailable, context.DeadlineExceeded)
		}
		var certificateError *tls.CertificateVerificationError
		if errors.Is(err, ErrCertificate) || errors.As(err, &certificateError) {
			return errors.Join(ErrUnavailable, ErrCertificate)
		}
		return ErrUnavailable
	}
	defer func() { _ = response.Body.Close() }()
	switch response.StatusCode {
	case http.StatusOK, http.StatusCreated:
	case http.StatusNotFound:
		return &rejection{errors.Join(ErrDenied, ErrMissing)}
	case http.StatusUnauthorized, http.StatusForbidden:
		return &rejection{ErrDenied}
	case http.StatusConflict, http.StatusPreconditionFailed:
		return &rejection{ErrChanged}
	case http.StatusBadRequest:
		return &rejection{ErrPolicy}
	default:
		return ErrUnavailable
	}
	data, err = io.ReadAll(io.LimitReader(response.Body, maxResponse+1))
	if errors.Is(err, context.DeadlineExceeded) {
		return errors.Join(ErrUnavailable, context.DeadlineExceeded)
	}
	if err != nil || len(data) > maxResponse ||
		json.Unmarshal(data, out) != nil {
		return ErrUnavailable
	}
	return nil
}

func (c *Client) Get(ctx context.Context, refresh bool) (Application, error) {
	if c.config.Application == "" {
		return Application{}, ErrInvalid
	}
	query := url.Values{}
	if refresh {
		query.Set("refresh", "hard")
	}
	var wire applicationWire
	if err := c.request(ctx, http.MethodGet, "", query, nil, &wire); err != nil {
		return Application{}, err
	}
	return c.projectForConnection(ctx, wire)
}

var ErrClusterNotReadable = errors.New(
	"cluster name is missing, ambiguous, or unreadable by the ArgoCD token",
)

type registeredCluster struct {
	Name             string   `json:"name"`
	Server           string   `json:"server"`
	Namespaces       []string `json:"namespaces"`
	ClusterResources bool     `json:"clusterResources"`
}

// ClusterServer reads the registered endpoint from the configured ArgoCD
// instance. The Kubernetes endpoint is used as an identity, never dialed here.
func (c *Client) ClusterServer(
	ctx context.Context,
	name string,
) (string, error) {
	clusters, err := c.clusters(ctx)
	if err != nil {
		return "", err
	}
	var server string
	for _, cluster := range clusters {
		if cluster.Name != name {
			continue
		}
		if server != "" || !cluster.valid() {
			return "", ErrClusterNotReadable
		}
		server = strings.TrimRight(cluster.Server, "/")
	}
	if server == "" {
		return "", ErrClusterNotReadable
	}
	return server, nil
}

func (c *Client) ClusterNames(ctx context.Context) ([]string, error) {
	clusters, err := c.clusters(ctx)
	if err != nil {
		return nil, err
	}
	entries := make(map[string]int, len(clusters))
	for _, cluster := range clusters {
		entries[cluster.Name]++
	}
	names := make([]string, 0, len(clusters))
	for _, cluster := range clusters {
		if entries[cluster.Name] == 1 && cluster.valid() {
			names = append(names, cluster.Name)
		}
	}
	slices.Sort(names)
	return names, nil
}

func (c *Client) clusters(ctx context.Context) ([]registeredCluster, error) {
	u, _ := url.Parse(c.config.URL)
	u = u.JoinPath("api", "v1", "clusters")
	var list struct {
		Items []registeredCluster `json:"items"`
	}
	err := c.requestURL(ctx, http.MethodGet, u, nil, &list)
	if errors.Is(err, ErrDenied) {
		return nil, ErrClusterNotReadable
	}
	return list.Items, err
}

func (cluster registeredCluster) valid() bool {
	endpoint, err := url.Parse(cluster.Server)
	return cluster.Name != "" && len(cluster.Name) <= 253 &&
		strings.TrimSpace(cluster.Name) == cluster.Name &&
		strings.IndexFunc(cluster.Name, unicode.IsControl) == -1 &&
		len(cluster.Server) <= 2048 && err == nil &&
		endpoint.Scheme == "https" && endpoint.Hostname() != "" &&
		endpoint.User == nil && !endpoint.ForceQuery && endpoint.RawQuery == "" &&
		endpoint.Fragment == ""
}

func (c *Client) List(ctx context.Context) ([]Application, error) {
	scoped := *c
	scoped.config.Application = ""
	var list struct {
		Items []applicationWire `json:"items"`
	}
	if err := scoped.request(ctx, http.MethodGet, "", url.Values{}, nil, &list); err != nil {
		return nil, err
	}
	if len(list.Items) > 500 {
		return nil, ErrUnavailable
	}
	apps := make([]Application, 0, len(list.Items))
	for _, wire := range list.Items {
		app, err := scoped.project(wire)
		if err != nil {
			return nil, err
		}
		apps = append(apps, app)
	}
	return apps, nil
}

type Info struct {
	Name  string `json:"name"`
	Value string `json:"value"`
}

func (c *Client) Sync(
	ctx context.Context,
	snapshot Snapshot,
	operation string,
) (Application, error) {
	current, err := c.Get(ctx, false)
	if err != nil {
		return Application{}, err
	}
	return c.Submit(ctx, current, snapshot, operation, false)
}

func (c *Client) Submit(
	ctx context.Context,
	current Application,
	snapshot Snapshot,
	operation string,
	createNamespace bool,
) (Application, error) {
	if err := current.CheckSnapshot(snapshot); err != nil {
		return Application{}, err
	}
	request := struct {
		Name            string              `json:"name"`
		Namespace       string              `json:"appNamespace"`
		Project         string              `json:"project"`
		Revision        string              `json:"revision,omitempty"`
		Revisions       []string            `json:"revisions,omitempty"`
		SourcePositions []int               `json:"sourcePositions,omitempty"`
		Prune           bool                `json:"prune"`
		Infos           []Info              `json:"infos"`
		SyncOptions     map[string][]string `json:"syncOptions,omitempty"`
	}{Name: c.config.Application, Namespace: c.config.AppNamespace,
		Project: c.config.Project, Infos: []Info{{Name: "durpdeploy.operation", Value: operation}}}
	if createNamespace {
		// Per-operation options replace the Application's defaults.
		request.SyncOptions = map[string][]string{
			"items": {failOnSharedResource, "CreateNamespace=true"},
		}
	}
	if len(snapshot.Revisions) == 1 && !current.multipleSources {
		request.Revision = snapshot.Revisions[0]
	} else {
		request.Revisions = snapshot.Revisions
		for i := range snapshot.Revisions {
			request.SourcePositions = append(request.SourcePositions, i+1)
		}
	}
	var wire applicationWire
	if err := c.request(ctx, http.MethodPost, "sync", url.Values{}, request, &wire); err != nil {
		return Application{}, err
	}
	app, err := c.projectForConnection(ctx, wire)
	if err != nil || app.Identity != snapshot.Identity {
		return Application{}, ErrChanged
	}
	return app, nil
}
