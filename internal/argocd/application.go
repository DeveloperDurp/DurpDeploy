package argocd

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"reflect"
	"slices"
	"strings"
	"time"
	"unicode"
)

const DefaultApplicationNamespace = "argocd"

// swagger:model ArgoDestination
type Destination struct {
	Server    string `json:"server"`
	Name      string `json:"name"`
	Namespace string `json:"namespace"`
}

// swagger:model ArgoApplicationIdentity
type Identity struct {
	Name        string      `json:"name"`
	Namespace   string      `json:"namespace"`
	UID         string      `json:"uid"`
	Project     string      `json:"project"`
	Destination Destination `json:"destination"`
}

// FieldError describes a correction without including submitted values.
type FieldError struct {
	Field   string
	Message string
}

func (e *FieldError) Error() string { return e.Message }
func (e *FieldError) Unwrap() error { return ErrInvalid }

func (a Identity) ValidateGrant() error {
	switch {
	case a.UID != "":
		return ErrInvalid
	case !validName(a.Project, 253):
		return &FieldError{
			"app_project",
			"Enter the AppProject name, such as team-apps.",
		}
	case !validName(a.Name, 253):
		return &FieldError{
			"app_name",
			"Enter a lowercase Application name, such as team-app-dev.",
		}
	case !validNamespace(a.Namespace):
		return &FieldError{
			"app_namespace",
			"Enter a lowercase Application namespace, such as argocd.",
		}
	case !validNamespace(a.Destination.Namespace):
		return &FieldError{
			"destination_namespace",
			"Enter a lowercase workload namespace, such as team-app-dev.",
		}
	}
	destination := a.Destination
	if (destination.Server == "" && destination.Name == "") ||
		len(destination.Name) > 253 || len(destination.Server) > 2048 ||
		strings.IndexFunc(destination.Name, unicode.IsControl) != -1 {
		return &FieldError{
			"destination_name",
			"Select a registered destination cluster.",
		}
	}
	if destination.Server != "" {
		endpoint, err := url.Parse(destination.Server)
		if err != nil || endpoint.Hostname() == "" || endpoint.User != nil ||
			endpoint.RawQuery != "" || endpoint.Fragment != "" {
			return &FieldError{
				"destination_name",
				"Use a valid destination cluster.",
			}
		}
	}
	return nil
}

// swagger:model ArgoResource
type Resource struct {
	Children  []ResourceChild `json:"children,omitempty"`
	Group     string          `json:"group"`
	Kind      string          `json:"kind"`
	Version   string          `json:"version,omitempty"`
	Namespace string          `json:"namespace"`
	Name      string          `json:"name"`
	Sync      string          `json:"sync"`
	Health    string          `json:"health"`
}

// swagger:model ArgoApplication
type Application struct {
	Identity
	Sync                 string     `json:"sync"`
	Health               string     `json:"health"`
	ReconciledAt         time.Time  `json:"reconciled_at"`
	AutoSync             bool       `json:"auto_sync"`
	Revisions            []string   `json:"revisions"`
	Resources            []Resource `json:"resources"`
	Truncated            bool       `json:"truncated"`
	TreeIncomplete       bool       `json:"tree_incomplete,omitempty"`
	Fingerprint          string     `json:"-"`
	ActiveOperation      string     `json:"-"`
	Operation            string     `json:"-"`
	Phase                string     `json:"-"`
	OperationFinishedAt  time.Time  `json:"-"`
	OperationRevisions   []string   `json:"-"`
	PruneOnlyOutOfSync   bool       `json:"-"`
	FailedSyncResources  int        `json:"-"`
	MissingSyncNamespace bool       `json:"-"`
	FailedSyncNamespace  bool       `json:"-"`
	sources              []sourceWire
	multipleSources      bool
	revisionReady        bool
	comparisonRulesMatch bool
}

func (a Application) HasCurrentComparison() bool {
	return a.revisionReady && a.comparisonRulesMatch &&
		!a.ReconciledAt.IsZero() && a.Sync != "Unknown"
}

// swagger:model ArgoApplicationSnapshot
type Snapshot struct {
	Identity
	Fingerprint             string   `json:"fingerprint"`
	Revisions               []string `json:"revisions"`
	AppProjectToCreate      string   `json:"app_project_to_create,omitempty"`
	AppProjectToUpdate      string   `json:"app_project_to_update,omitempty"`
	AppProjectSource        string   `json:"app_project_source,omitempty"`
	AppProjectResourceKinds []string `json:"app_project_resource_kinds,omitempty"`
	CreatedAppProjectUID    string   `json:"created_app_project_uid,omitempty"`
}

func (a Application) Snapshot() (Snapshot, error) {
	if !a.revisionReady || len(a.Revisions) != len(a.sources) ||
		len(a.sources) == 0 ||
		a.ActiveOperation != "" {
		return Snapshot{}, ErrChanged
	}
	for i, source := range a.sources {
		revision := a.Revisions[i]
		if source.Chart == "" {
			if !gitRevision.MatchString(revision) {
				return Snapshot{}, ErrChanged
			}
		} else if revision == "" || revision != source.TargetRevision ||
			strings.ContainsAny(revision, "*<>=^~ \t\r\n") {
			return Snapshot{}, ErrChanged
		}
	}
	if err := a.CheckPolicy(a.Revisions); err != nil {
		return Snapshot{}, err
	}
	return Snapshot{
		Identity:    a.Identity,
		Fingerprint: a.Fingerprint,
		Revisions:   a.Revisions,
	}, nil
}

func (a Application) CheckPolicy(revisions []string) error {
	if len(revisions) != len(a.sources) {
		return ErrChanged
	}
	if a.AutoSync {
		for i, source := range a.sources {
			if revisions[i] != source.TargetRevision {
				return ErrPolicy
			}
		}
	}
	return nil
}

type sourceWire struct {
	Chart          string `json:"chart"`
	TargetRevision string `json:"targetRevision"`
}

func (a Application) CheckSnapshot(snapshot Snapshot) error {
	if a.Identity != snapshot.Identity ||
		a.Fingerprint != snapshot.Fingerprint ||
		a.ActiveOperation != "" {
		return ErrChanged
	}
	return a.CheckPolicy(snapshot.Revisions)
}

type operationWire struct {
	Info []Info `json:"info"`
	Sync *struct {
		Revision  string   `json:"revision"`
		Revisions []string `json:"revisions"`
	} `json:"sync"`
}

func operationID(op *operationWire) string {
	if op == nil {
		return ""
	}
	for _, info := range op.Info {
		if info.Name == "durpdeploy.operation" && len(info.Value) <= 128 {
			return info.Value
		}
	}
	return ""
}

type applicationWire struct {
	Metadata struct {
		Name              string            `json:"name"`
		Namespace         string            `json:"namespace"`
		UID               string            `json:"uid,omitempty"`
		ResourceVersion   string            `json:"resourceVersion,omitempty"`
		Annotations       map[string]string `json:"annotations,omitempty"`
		Labels            map[string]string `json:"labels,omitempty"`
		Finalizers        []string          `json:"finalizers,omitempty"`
		DeletionTimestamp *time.Time        `json:"deletionTimestamp"`
	} `json:"metadata"`
	Spec      json.RawMessage       `json:"spec"`
	Operation *operationWire        `json:"operation"`
	Status    applicationStatusWire `json:"status"`
}

type applicationStatusWire struct {
	Sync struct {
		Status     string          `json:"status"`
		Revision   string          `json:"revision"`
		Revisions  []string        `json:"revisions"`
		ComparedTo json.RawMessage `json:"comparedTo"`
	} `json:"sync"`
	Health struct {
		Status string `json:"status"`
	} `json:"health"`
	ReconciledAt   time.Time      `json:"reconciledAt"`
	Resources      []resourceWire `json:"resources"`
	OperationState *struct {
		Operation  operationWire `json:"operation"`
		Phase      string        `json:"phase"`
		FinishedAt time.Time     `json:"finishedAt"`
		SyncResult struct {
			Resources []syncResultResourceWire `json:"resources"`
		} `json:"syncResult"`
	} `json:"operationState"`
}

type syncResultResourceWire struct {
	Group     string `json:"group"`
	Kind      string `json:"kind"`
	Name      string `json:"name"`
	Namespace string `json:"namespace"`
	Status    string `json:"status"`
	Message   string `json:"message"`
}

type resourceWire struct {
	Group           string `json:"group"`
	Kind            string `json:"kind"`
	Version         string `json:"version"`
	Namespace       string `json:"namespace"`
	Name            string `json:"name"`
	Status          string `json:"status"`
	RequiresPruning bool   `json:"requiresPruning"`
	Health          struct {
		Status string `json:"status"`
	} `json:"health"`
}

type applicationSpecWire struct {
	Project           string          `json:"project"`
	Destination       Destination     `json:"destination"`
	Source            sourceWire      `json:"source"`
	Sources           []sourceWire    `json:"sources"`
	SyncPolicy        *syncPolicyWire `json:"syncPolicy"`
	IgnoreDifferences []any           `json:"ignoreDifferences"`
}

type syncPolicyWire struct {
	Automated *struct {
		Enabled *bool `json:"enabled"`
	} `json:"automated"`
}

func (c *Client) project(wire applicationWire) (Application, error) {
	var spec applicationSpecWire
	if json.Unmarshal(wire.Spec, &spec) != nil {
		return Application{}, ErrChanged
	}
	if spec.Project == "" {
		spec.Project = "default"
	}
	if err := c.validateApplication(wire, spec); err != nil {
		return Application{}, err
	}
	fingerprint, err := specFingerprint(wire.Spec)
	if err != nil {
		return Application{}, err
	}
	a := Application{
		Identity: Identity{
			Name: wire.Metadata.Name, Namespace: wire.Metadata.Namespace,
			UID: wire.Metadata.UID, Project: spec.Project,
			Destination: spec.Destination,
		},
		Sync:         syncStatus(wire.Status.Sync.Status),
		Health:       healthStatus(wire.Status.Health.Status),
		ReconciledAt: wire.Status.ReconciledAt,
		Fingerprint:  fingerprint, Resources: make([]Resource, 0),
		multipleSources: len(spec.Sources) > 0,
	}
	if err := a.projectRevisions(spec, wire.Status); err != nil {
		return Application{}, err
	}
	a.revisionReady = sourceFingerprint(wire.Spec) ==
		sourceFingerprint(wire.Status.Sync.ComparedTo) &&
		len(wire.Status.Sync.ComparedTo) > 0
	var comparedTo struct {
		IgnoreDifferences []any `json:"ignoreDifferences"`
	}
	a.comparisonRulesMatch = json.Unmarshal(
		wire.Status.Sync.ComparedTo,
		&comparedTo,
	) == nil &&
		slices.EqualFunc(
			spec.IgnoreDifferences,
			comparedTo.IgnoreDifferences,
			reflect.DeepEqual,
		)
	if spec.SyncPolicy != nil && spec.SyncPolicy.Automated != nil {
		a.AutoSync = spec.SyncPolicy.Automated.Enabled == nil ||
			*spec.SyncPolicy.Automated.Enabled
	}
	a.projectOperation(wire)
	a.PruneOnlyOutOfSync = pruneOnlyOutOfSync(a.Sync, wire.Status.Resources)
	if err := a.projectResources(wire.Status.Resources); err != nil {
		return Application{}, err
	}
	return a, nil
}

func (c *Client) projectForConnection(
	ctx context.Context, wire applicationWire,
) (Application, error) {
	app, err := c.project(wire)
	if err != nil {
		return app, err
	}
	cluster := c.config.namedCluster
	destination := &app.Destination
	switch {
	case cluster.Name == "":
	case destination.Name == "":
		if strings.TrimRight(destination.Server, "/") == cluster.Server {
			destination.Server = cluster.Server
		}
	case destination.Name == cluster.Name && destination.Server == "":
		server, err := c.ClusterServer(ctx, cluster.Name)
		if err != nil && !errors.Is(err, ErrClusterNotReadable) {
			return Application{}, err
		}
		if server == cluster.Server {
			destination.Server, destination.Name = server, ""
		}
	}
	// Keep a mismatched destination visible to snapshot and grant checks.
	// The runner can still correlate a previously submitted operation.
	return app, nil
}

func (c *Client) validateApplication(
	wire applicationWire,
	spec applicationSpecWire,
) error {
	if wire.Metadata.DeletionTimestamp != nil ||
		!validName(wire.Metadata.Name, 253) ||
		wire.Metadata.UID == "" ||
		len(wire.Metadata.UID) > 128 ||
		wire.Metadata.Namespace != c.config.AppNamespace ||
		(c.config.Application != "" && wire.Metadata.Name != c.config.Application) ||
		!validNamespace(spec.Destination.Namespace) ||
		(spec.Destination.Server == "" && spec.Destination.Name == "") ||
		len(spec.Destination.Server) > 2048 ||
		len(spec.Destination.Name) > 253 {
		return ErrChanged
	}
	if spec.Project != c.config.Project {
		return ErrChanged
	}
	if spec.Destination.Server != "" {
		endpoint, err := url.Parse(spec.Destination.Server)
		if err != nil || endpoint.Hostname() == "" || endpoint.User != nil ||
			endpoint.RawQuery != "" ||
			endpoint.Fragment != "" {
			return ErrChanged
		}
	}
	return nil
}

func specFingerprint(raw json.RawMessage) (string, error) {
	// Canonicalize the full private spec so parameter changes invalidate an
	// approval without putting Helm values or Secret-derived text in responses.
	var canonical any
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	if decoder.Decode(&canonical) != nil {
		return "", ErrUnavailable
	}
	encoded, _ := json.Marshal(canonical)
	digest := sha256.Sum256(encoded)
	return hex.EncodeToString(digest[:]), nil
}

func (a *Application) projectRevisions(
	spec applicationSpecWire,
	status applicationStatusWire,
) error {
	a.sources = spec.Sources
	a.Revisions = status.Sync.Revisions
	if !a.multipleSources {
		a.sources = []sourceWire{spec.Source}
		a.Revisions = []string{status.Sync.Revision}
	}
	if len(a.sources) > 8 {
		return ErrUnavailable
	}
	if len(a.Revisions) > 8 {
		return ErrUnavailable
	}
	for i := range a.Revisions {
		if len(a.Revisions[i]) > 256 {
			a.Revisions[i] = ""
		}
		if i < len(a.sources) && a.sources[i].Chart == "" &&
			!gitRevision.MatchString(a.Revisions[i]) {
			a.Revisions[i] = ""
		}
	}
	return nil
}

func (a *Application) projectOperation(wire applicationWire) {
	if wire.Operation != nil {
		a.ActiveOperation = operationID(wire.Operation)
		if a.ActiveOperation == "" {
			a.ActiveOperation = "foreign"
		}
	}
	state := wire.Status.OperationState
	if state == nil {
		return
	}
	a.Operation, a.Phase = operationID(&state.Operation), state.Phase
	a.OperationFinishedAt = state.FinishedAt
	if state.Phase == "Failed" || state.Phase == "Error" {
		a.projectSyncFailures(state.SyncResult.Resources)
	}
	if state.Operation.Sync != nil {
		a.OperationRevisions = state.Operation.Sync.Revisions
		if !a.multipleSources {
			a.OperationRevisions = []string{state.Operation.Sync.Revision}
		}
	}
	if (state.Phase == "Running" || state.Phase == "Terminating") &&
		a.ActiveOperation == "" {
		a.ActiveOperation = a.Operation
		if a.ActiveOperation == "" {
			a.ActiveOperation = "foreign"
		}
	}
}

func (a *Application) projectSyncFailures(results []syncResultResourceWire) {
	missing := fmt.Sprintf("namespaces %q not found", a.Destination.Namespace)
	for _, result := range results {
		if result.Status != "SyncFailed" {
			continue
		}
		if result.Group == "" && result.Kind == "Namespace" &&
			result.Name == a.Destination.Namespace && result.Namespace == "" {
			a.FailedSyncNamespace = true
			continue
		}
		if result.Namespace != a.Destination.Namespace {
			continue
		}
		a.FailedSyncResources++
		// Remote messages may contain workload secrets. Keep only the signal.
		if strings.Contains(result.Message, missing) {
			a.MissingSyncNamespace = true
		}
	}
}

func pruneOnlyOutOfSync(sync string, resources []resourceWire) bool {
	if sync != "OutOfSync" {
		return false
	}
	hasPrune := false
	for _, resource := range resources {
		if resource.Status != "OutOfSync" {
			continue
		}
		if !resource.RequiresPruning {
			return false
		}
		hasPrune = true
	}
	return hasPrune
}

func (a *Application) projectResources(resources []resourceWire) error {
	for _, resource := range resources {
		if resource.Namespace != a.Destination.Namespace {
			continue
		}
		if len(a.Resources) == 500 {
			a.Truncated = true
			break
		}
		if len(resource.Group) > 253 || len(resource.Kind) > 253 ||
			!validResourceName(resource.Name) {
			return ErrUnavailable
		}
		a.Resources = append(
			a.Resources,
			Resource{Group: resource.Group, Kind: resource.Kind,
				Version:   componentVersion(resource.Version),
				Namespace: resource.Namespace, Name: resource.Name, Sync: syncStatus(resource.Status),
				Health: healthStatus(resource.Health.Status)},
		)
	}
	return nil
}

func sourceFingerprint(raw json.RawMessage) string {
	var object map[string]json.RawMessage
	if json.Unmarshal(raw, &object) != nil {
		return ""
	}
	selected := map[string]json.RawMessage{}
	// ArgoCD emits an empty comparedTo.source for multiple-source Applications.
	sourceKey := "source"
	var sources []json.RawMessage
	if value, ok := object["sources"]; ok {
		if json.Unmarshal(value, &sources) != nil {
			return ""
		}
		if len(sources) > 0 {
			sourceKey = "sources"
		}
	}
	for _, key := range []string{sourceKey, "destination"} {
		if value, ok := object[key]; ok {
			selected[key] = value
		}
	}
	encoded, _ := json.Marshal(selected)
	var canonical any
	decoder := json.NewDecoder(bytes.NewReader(encoded))
	decoder.UseNumber()
	if decoder.Decode(&canonical) != nil {
		return ""
	}
	encoded, _ = json.Marshal(canonical)
	return string(encoded)
}

func validResourceName(value string) bool {
	return value != "" && len(value) <= 1024 && value != "." &&
		value != ".." && !strings.ContainsAny(value, "/%") &&
		strings.IndexFunc(value, unicode.IsControl) < 0
}

func syncStatus(value string) string {
	switch value {
	case "Synced", "OutOfSync":
		return value
	}
	return "Unknown"
}

func healthStatus(value string) string {
	switch value {
	case "Healthy", "Progressing", "Degraded", "Suspended", "Missing":
		return value
	}
	return "Unknown"
}
