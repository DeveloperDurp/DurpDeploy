package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/url"
	"slices"
	"strings"

	"durpdeploy/internal/argocd"
	"durpdeploy/internal/auth"
	"durpdeploy/internal/db"
	"durpdeploy/internal/gitargocd"
	"durpdeploy/internal/gitsteps"
	"durpdeploy/internal/repository"
)

// swagger:model GitArgoTargetInspection
type gitArgoTargetInspection struct {
	Environment   string            `json:"environment,omitempty"`
	ManifestPath  string            `json:"manifest_path"`
	Mode          string            `json:"mode"`
	ChartName     string            `json:"chart_name,omitempty"`
	ChartVersion  string            `json:"chart_version,omitempty"`
	ResourceCount int               `json:"resource_count,omitempty"`
	Resources     []argocd.Resource `json:"resources,omitempty"`
}

// swagger:model GitArgoPreviewSummary
type gitArgoPreviewSummary struct {
	WorkloadPath   string                    `json:"workload_path"`
	ArchiveSHA256  string                    `json:"archive_sha256"`
	TargetChanges  []gitargocd.TargetChange  `json:"target_changes"`
	FileChanges    []gitargocd.FileChange    `json:"file_changes"`
	Inspections    []gitArgoTargetInspection `json:"inspections"`
	ArgoCDRevision string                    `json:"argocd_revision,omitempty"`
}

var (
	errArgoGitExternalApp = errors.New(
		"git ArgoCD management applies only to DurpDeploy-managed Applications, not existing external ArgoCD Applications",
	)
	errGitArgoCandidateInvalid = errors.New(
		"staged Git ArgoCD revision fails current validation",
	)
	errGitArgoTargetBusy = errors.New(
		"cannot update ArgoCD target settings while a synchronization operation is unsettled",
	)
	errGitArgoUnauthorizedTarget = errors.New(
		"manifest references an unauthorized or unknown ArgoCD package target",
	)
	errGitArgoInvalidWorkload = errors.New(
		"workload manifests or Helm chart failed validation",
	)
)

type gitArgoPlan struct {
	summary              gitArgoPreviewSummary
	requiresConfirmation bool
	tokenPart            string
	desired              gitargocd.Snapshot
	targetEnvIDs         map[string]int64
	desiredPaths         map[string]string
	currentPaths         map[string]string
	legacyPaths          map[string]string
	desiredRevision      string
}

func redactGitArgoPreviewForReader(
	ctx context.Context,
	summary *gitArgoPreviewSummary,
) {
	if summary == nil || auth.CanAuthor(ctx) {
		return
	}
	for i := range summary.FileChanges {
		summary.FileChanges[i].Diff = ""
	}
}

func (h *StepHandler) buildGitArgoPlan(
	ctx context.Context,
	q *db.Queries,
	row db.ProjectGitStep,
	source gitsteps.Source,
	strictTargets bool,
) (*gitArgoPlan, error) {
	if row.PendingArgocdSnapshot == "" {
		return nil, nil
	}
	if err := ensureArgoGitManagedMode(ctx, q, row.ProjectID); err != nil {
		return nil, err
	}
	desired, err := h.repo.DecryptGitArgoSnapshot(row.PendingArgocdSnapshot)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", errGitArgoCandidateInvalid, err)
	}
	var applied *gitargocd.Snapshot
	if row.AppliedArgocdSnapshot != "" {
		dec, decErr := h.repo.DecryptGitArgoSnapshot(row.AppliedArgocdSnapshot)
		if decErr != nil {
			return nil, decErr
		}
		applied = &dec
	}
	folder := normalizeGitSource(source).Folder
	if err := desired.Manifest.ValidateWorkloadLayout(folder); err != nil {
		return nil, fmt.Errorf("%w: %w", errGitArgoCandidateInvalid, err)
	}
	inspections, err := h.validateGitArgoSnapshot(
		ctx, q, row.ProjectID, desired, strictTargets,
	)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", errGitArgoCandidateInvalid, err)
	}
	targets, err := q.ListArgoPackageConfigsByProject(ctx, row.ProjectID)
	if err != nil {
		return nil, err
	}
	connections, err := q.ListArgoConnections(ctx, row.ProjectID)
	if err != nil {
		return nil, err
	}
	targetRevisions := make(map[int64]int64, len(connections))
	for _, conn := range connections {
		targetRevisions[conn.EnvironmentID] = conn.Revision
	}
	currentPaths := make(map[string]string, len(targets))
	legacyPaths := make(map[string]string, len(targets))
	desiredPaths := make(map[string]string, len(targets))
	targetEnvIDs := make(map[string]int64, len(targets))
	targetOwnerKeys := make(map[int64]string, len(targets))
	for _, target := range targets {
		currentPaths[target.EnvironmentName] = target.ManifestPath
		legacyPaths[target.EnvironmentName] = target.LegacyManifestPath
		desiredPaths[target.EnvironmentName] = desired.Manifest.EffectiveManifestPath(
			target.EnvironmentName,
		)
		targetEnvIDs[target.EnvironmentName] = target.EnvironmentID
		targetOwnerKeys[target.EnvironmentID] = target.OwnerKey
	}
	diff := gitargocd.ComputeDiff(currentPaths, applied, desired)
	desiredRevision := gitargocd.TargetStateRevision(
		desiredPaths,
		desired.ArchiveSHA256,
	)
	tokenPayload, err := json.Marshal(struct {
		ProjectID       int64
		AppliedSHA      string
		AppliedArgoRev  string
		CurrentPaths    map[string]string
		TargetEnvIDs    map[string]int64
		TargetOwnerKeys map[int64]string
		TargetRevisions map[int64]int64
		ArchiveSHA256   string
		DesiredRev      string
	}{
		ProjectID:       row.ProjectID,
		AppliedSHA:      row.AppliedSha,
		AppliedArgoRev:  row.AppliedArgocdRevision,
		CurrentPaths:    currentPaths,
		TargetEnvIDs:    targetEnvIDs,
		TargetOwnerKeys: targetOwnerKeys,
		TargetRevisions: targetRevisions,
		ArchiveSHA256:   desired.ArchiveSHA256,
		DesiredRev:      desiredRevision,
	})
	if err != nil {
		return nil, err
	}
	return &gitArgoPlan{
		summary: gitArgoPreviewSummary{
			WorkloadPath:   desired.Manifest.WorkloadPath,
			ArchiveSHA256:  desired.ArchiveSHA256,
			TargetChanges:  diff.TargetChanges,
			FileChanges:    diff.FileChanges,
			Inspections:    inspections,
			ArgoCDRevision: desiredRevision,
		},
		requiresConfirmation: diff.RequiresConfirmation,
		tokenPart:            gitsteps.Revision(tokenPayload),
		desired:              desired,
		targetEnvIDs:         targetEnvIDs,
		desiredPaths:         desiredPaths,
		currentPaths:         currentPaths,
		legacyPaths:          legacyPaths,
		desiredRevision:      desiredRevision,
	}, nil
}

func (p *gitArgoPlan) apply(
	ctx context.Context,
	repo *repository.Repository,
	q *db.Queries,
	projectID int64,
	source gitsteps.Source,
	commitSHA string,
) (appliedRev, appliedSourceJSON, appliedCiphertext string, err error) {
	for _, envName := range slices.Sorted(maps.Keys(p.desiredPaths)) {
		afterPath := p.desiredPaths[envName]
		pathChanged := p.currentPaths[envName] != afterPath
		if !pathChanged && p.legacyPaths[envName] != "" {
			continue
		}
		envID := p.targetEnvIDs[envName]
		if pathChanged {
			unsettled, err := q.HasTargetUnsettledArgoSync(
				ctx,
				db.HasTargetUnsettledArgoSyncParams{
					ProjectID:     projectID,
					EnvironmentID: envID,
				},
			)
			if err != nil {
				return "", "", "", err
			}
			if unsettled != 0 {
				return "", "", "", errGitArgoTargetBusy
			}
		}
		if err := q.UpdateArgoPackageManifestPath(
			ctx,
			db.UpdateArgoPackageManifestPathParams{
				ManifestPath:  afterPath,
				ProjectID:     projectID,
				EnvironmentID: envID,
			},
		); err != nil {
			return "", "", "", err
		}
		if pathChanged {
			if err := q.InvalidateReadyArgoSyncRequests(
				ctx,
				db.InvalidateReadyArgoSyncRequestsParams{
					ProjectID:     projectID,
					EnvironmentID: envID,
				},
			); err != nil {
				return "", "", "", err
			}
		}
	}
	approvedByID := make(map[int64]string, len(p.desiredPaths))
	for envName, envID := range p.targetEnvIDs {
		if targetPath := p.desiredPaths[envName]; targetPath != "" {
			approvedByID[envID] = targetPath
		}
	}
	appliedSnapshot := p.desired
	appliedSnapshot.CommitSHA = commitSHA
	appliedSnapshot.ApprovedTargetPaths = approvedByID
	encrypted, err := repo.EncryptGitArgoSnapshot(appliedSnapshot)
	if err != nil {
		return "", "", "", err
	}
	sourceBytes, err := json.Marshal(normalizeGitSource(source))
	if err != nil {
		return "", "", "", err
	}
	return p.desiredRevision, string(sourceBytes), encrypted, nil
}

func (h *StepHandler) validateGitArgoSnapshot(
	ctx context.Context,
	q *db.Queries,
	projectID int64,
	snapshot gitargocd.Snapshot,
	requireTargetMatch bool,
) ([]gitArgoTargetInspection, error) {
	if err := snapshot.Manifest.NormalizeAndValidate(); err != nil {
		return nil, err
	}
	if err := ensureArgoGitManagedMode(ctx, q, projectID); err != nil {
		return nil, err
	}
	zipBytes, archiveSHA, err := gitargocd.BuildWorkloadZIP(snapshot.Files)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", errGitArgoInvalidWorkload, err)
	}
	if archiveSHA != snapshot.ArchiveSHA256 ||
		int64(len(zipBytes)) != snapshot.ArchiveSize {
		return nil, errors.New("workload snapshot digest mismatch")
	}
	targets, err := q.ListArgoPackageConfigsByProject(ctx, projectID)
	if err != nil {
		return nil, err
	}
	connections, err := q.ListArgoConnections(ctx, projectID)
	if err != nil {
		return nil, err
	}
	namespaces := make(map[int64]string, len(connections))
	for _, conn := range connections {
		var identity argocd.Identity
		if err := json.Unmarshal([]byte(conn.IdentityJson), &identity); err != nil {
			return nil, errors.New("invalid ArgoCD target identity")
		}
		namespaces[conn.EnvironmentID] = identity.Destination.Namespace
	}
	targetNames := make(map[string]bool, len(targets))
	for _, target := range targets {
		targetNames[target.EnvironmentName] = true
	}
	if requireTargetMatch || len(targets) > 0 {
		for _, envName := range slices.Sorted(
			maps.Keys(snapshot.Manifest.Targets),
		) {
			if !targetNames[envName] {
				return nil, fmt.Errorf(
					"%w: %q",
					errGitArgoUnauthorizedTarget,
					envName,
				)
			}
		}
	}
	var inspections []gitArgoTargetInspection
	if len(targets) > 0 {
		for _, target := range targets {
			dir := snapshot.Manifest.EffectiveManifestPath(
				target.EnvironmentName,
			)
			ns := namespaces[target.EnvironmentID]
			if ns == "" {
				ns = "default"
			}
			inspected, err := argocd.InspectWorkloadZIPBytes(
				ctx, zipBytes, dir, ns,
			)
			if err != nil {
				return nil, fmt.Errorf(
					"%w: target %q (%s): %w",
					errGitArgoInvalidWorkload,
					target.EnvironmentName,
					dir,
					err,
				)
			}
			inspections = append(inspections, gitArgoTargetInspection{
				Environment:   target.EnvironmentName,
				ManifestPath:  dir,
				Mode:          inspected.Mode,
				ChartName:     inspected.ChartName,
				ChartVersion:  inspected.ChartVersion,
				ResourceCount: len(inspected.Resources),
				Resources:     inspected.Resources,
			})
		}
		return inspections, nil
	}
	if len(snapshot.Manifest.Targets) > 0 {
		for _, envName := range slices.Sorted(
			maps.Keys(snapshot.Manifest.Targets),
		) {
			dir := snapshot.Manifest.Targets[envName].ManifestPath
			inspected, err := argocd.InspectWorkloadZIPBytes(
				ctx, zipBytes, dir, "default",
			)
			if err != nil {
				return nil, fmt.Errorf(
					"%w: target %q (%s): %w",
					errGitArgoInvalidWorkload,
					envName,
					dir,
					err,
				)
			}
			inspections = append(inspections, gitArgoTargetInspection{
				Environment:   envName,
				ManifestPath:  dir,
				Mode:          inspected.Mode,
				ChartName:     inspected.ChartName,
				ChartVersion:  inspected.ChartVersion,
				ResourceCount: len(inspected.Resources),
				Resources:     inspected.Resources,
			})
		}
		return inspections, nil
	}
	inspected, err := argocd.InspectWorkloadZIPBytes(
		ctx, zipBytes, snapshot.Manifest.ManifestPath, "default",
	)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", errGitArgoInvalidWorkload, err)
	}
	return []gitArgoTargetInspection{{
		ManifestPath:  snapshot.Manifest.ManifestPath,
		Mode:          inspected.Mode,
		ChartName:     inspected.ChartName,
		ChartVersion:  inspected.ChartVersion,
		ResourceCount: len(inspected.Resources),
		Resources:     inspected.Resources,
	}}, nil
}

func (h *StepHandler) gitArgoDrifted(
	ctx context.Context,
	q *db.Queries,
	row db.ProjectGitStep,
) (bool, error) {
	if row.AppliedSha == "" || row.AppliedArgocdRevision == "" ||
		row.AppliedArgocdSnapshot == "" {
		return false, nil
	}
	applied, err := h.repo.DecryptGitArgoSnapshot(row.AppliedArgocdSnapshot)
	if err != nil {
		return false, err
	}
	targets, err := q.ListArgoPackageConfigsByProject(ctx, row.ProjectID)
	if err != nil {
		return false, err
	}
	currentPaths := make(map[string]string, len(targets))
	for _, target := range targets {
		currentPaths[target.EnvironmentName] = target.ManifestPath
	}
	return gitargocd.TargetStateRevision(
		currentPaths,
		applied.ArchiveSHA256,
	) != row.AppliedArgocdRevision, nil
}

func restoreArgoLegacyPathsOnDisconnect(
	ctx context.Context,
	q *db.Queries,
	projectID int64,
) error {
	targets, err := q.ListArgoPackageConfigsByProject(ctx, projectID)
	if err != nil {
		return err
	}
	for _, target := range targets {
		if target.LegacyManifestPath == "" {
			continue
		}
		pathChanged := target.LegacyManifestPath != target.ManifestPath
		if pathChanged {
			unsettled, err := q.HasTargetUnsettledArgoSync(
				ctx,
				db.HasTargetUnsettledArgoSyncParams{
					ProjectID:     projectID,
					EnvironmentID: target.EnvironmentID,
				},
			)
			if err != nil {
				return err
			}
			if unsettled != 0 {
				return errGitArgoTargetBusy
			}
		}
		if err := q.RestoreArgoPackageLegacyManifestPath(
			ctx,
			db.RestoreArgoPackageLegacyManifestPathParams{
				ProjectID:     projectID,
				EnvironmentID: target.EnvironmentID,
			},
		); err != nil {
			return err
		}
		if pathChanged {
			if err := q.InvalidateReadyArgoSyncRequests(
				ctx,
				db.InvalidateReadyArgoSyncRequestsParams{
					ProjectID:     projectID,
					EnvironmentID: target.EnvironmentID,
				},
			); err != nil {
				return err
			}
		}
	}
	return nil
}

func appliedSourceMatches(row db.ProjectGitStep) bool {
	if row.AppliedSha == "" || row.AppliedSourceJson == "" {
		return false
	}
	var configured repository.StoredGitStepSource
	if err := json.Unmarshal([]byte(row.SourceJson), &configured); err != nil {
		return false
	}
	var applied gitsteps.Source
	if err := json.Unmarshal(
		[]byte(row.AppliedSourceJson),
		&applied,
	); err != nil {
		return false
	}
	return normalizeGitSource(configured.Source) == normalizeGitSource(applied)
}

func normalizeGitSource(source gitsteps.Source) gitsteps.Source {
	if source.Folder == "" {
		source.Folder = gitsteps.DefaultFolder
	}
	return source
}

func sameGitEndpoint(a, b string) bool {
	return canonicalGitEndpoint(a) == canonicalGitEndpoint(b)
}

func canonicalGitEndpoint(raw string) string {
	trimmed := strings.TrimSpace(raw)
	parsed, err := url.Parse(trimmed)
	if err != nil || parsed.Scheme == "" || parsed.Host == "" {
		return strings.TrimRight(trimmed, "/")
	}
	p := strings.TrimRight(parsed.EscapedPath(), "/")
	return strings.ToLower(parsed.Scheme) + "://" +
		strings.ToLower(parsed.Host) + p
}

// sanitizeGitCheckError maps ArgoCD manifest/workload errors to safe categories
// before persisting last_error, which Viewers can inspect outside preview
// redaction. It never echoes raw ArgoCD manifest keys or workload excerpts.
func sanitizeGitCheckError(err error) string {
	switch {
	case err == nil:
		return ""
	case errors.Is(err, gitargocd.ErrManifestInvalid):
		return err.Error()
	case errors.Is(err, gitargocd.ErrWorkloadLayout):
		return gitargocd.ErrWorkloadLayout.Error()
	case errors.Is(err, gitsteps.ErrStepPathDenied):
		return gitsteps.ErrStepPathDenied.Error()
	case strings.Contains(err.Error(), "symlink"):
		return "repository contains a symlink"
	case strings.Contains(err.Error(), "submodule"):
		return "repository contains a submodule"
	case errors.Is(err, gitargocd.ErrWorkloadInvalid):
		return gitargocd.ErrWorkloadInvalid.Error()
	case errors.Is(err, errArgoGitExternalApp):
		return errArgoGitExternalApp.Error()
	case errors.Is(err, errGitArgoUnauthorizedTarget):
		return errGitArgoUnauthorizedTarget.Error()
	case errors.Is(err, errGitArgoInvalidWorkload):
		return errGitArgoInvalidWorkload.Error()
	case errors.Is(err, context.DeadlineExceeded):
		return "Git check timed out"
	case errors.Is(err, context.Canceled):
		return "Git check was canceled"
	default:
		return err.Error()
	}
}

func ensureArgoGitManagedMode(
	ctx context.Context,
	q *db.Queries,
	projectID int64,
) error {
	connections, err := q.ListArgoConnections(ctx, projectID)
	if err != nil {
		return err
	}
	if len(connections) == 0 {
		return nil
	}
	configs, err := q.ListArgoPackageConfigsByProject(ctx, projectID)
	if err != nil {
		return err
	}
	packageEnvs := make(map[int64]bool, len(configs))
	for _, cfg := range configs {
		packageEnvs[cfg.EnvironmentID] = true
	}
	for _, conn := range connections {
		if !packageEnvs[conn.EnvironmentID] {
			return errArgoGitExternalApp
		}
	}
	return nil
}
