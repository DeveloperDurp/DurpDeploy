package gitsteps

import (
	"bytes"
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"durpdeploy/internal/provenance"
	"durpdeploy/internal/stepdefinition"
)

var (
	ErrPushInvalid     = errors.New("invalid Git push request")
	ErrBranchExists    = errors.New("target branch already exists")
	ErrNoExportChanges = errors.New(
		"remote branch already matches the export",
	)
	ErrBaseBranchMissing = errors.New("configured branch not found on remote")
	ErrPushFailed        = errors.New("cannot push exported files to Git")
)

const (
	defaultExportCommitMessage = "Export DurpDeploy project steps"
	maxCommitMessageBytes      = 500
	maxMergeRequestTitleBytes  = 255
	maxReceiveProbeBytes       = 1 << 20
)

type PushRequest struct {
	Source             Source
	TargetBranch       string
	CommitMessage      string
	AuthorName         string
	AuthorEmail        string
	CreateMergeRequest bool
	MergeRequestTitle  string
	Credential         HTTPSCredential
	ValidateBase       func(reader *CommitReader) error
}

type PushResult struct {
	RepositoryURL      string `json:"repository_url"`
	BaseBranch         string `json:"base_branch"`
	Branch             string `json:"branch"`
	CommitSHA          string `json:"commit_sha"`
	MergeRequestURL    string `json:"merge_request_url,omitempty"`
	MergeRequestStatus string `json:"merge_request_status"`
}

func (req *PushRequest) normalize() error {
	if err := req.Source.Validate(); err != nil {
		return fmt.Errorf("%w: %w", ErrPushInvalid, err)
	}
	if err := req.Credential.Validate(); err != nil {
		return fmt.Errorf("%w: %w", ErrPushInvalid, err)
	}
	req.TargetBranch = strings.TrimSpace(req.TargetBranch)
	if req.TargetBranch == "" {
		suffix := strings.ToLower(rand.Text()[:6])
		req.TargetBranch = fmt.Sprintf(
			"durpdeploy/export-%s-%s",
			time.Now().UTC().Format("20060102-150405"),
			suffix,
		)
	}
	if len(req.TargetBranch) > 255 || !validBranch(req.TargetBranch) {
		return fmt.Errorf(
			"%w: branch must be a valid Git branch name",
			ErrPushInvalid,
		)
	}
	if req.TargetBranch == req.Source.Branch {
		return fmt.Errorf(
			"%w: target branch must differ from configured branch %q",
			ErrBranchExists,
			req.Source.Branch,
		)
	}
	req.CommitMessage = strings.TrimSpace(req.CommitMessage)
	if req.CommitMessage == "" {
		req.CommitMessage = defaultExportCommitMessage
	}
	if len(req.CommitMessage) > maxCommitMessageBytes ||
		strings.ContainsRune(req.CommitMessage, 0) {
		return fmt.Errorf(
			"%w: commit_message must be at most %d bytes without NUL",
			ErrPushInvalid,
			maxCommitMessageBytes,
		)
	}
	req.MergeRequestTitle = strings.TrimSpace(req.MergeRequestTitle)
	if req.MergeRequestTitle == "" {
		first, _, _ := strings.Cut(req.CommitMessage, "\n")
		req.MergeRequestTitle = strings.TrimSpace(
			truncateUTF8(strings.TrimSpace(first), maxMergeRequestTitleBytes),
		)
	}
	if len(req.MergeRequestTitle) > maxMergeRequestTitleBytes ||
		hasControlChar(req.MergeRequestTitle) {
		return fmt.Errorf(
			"%w: merge_request_title must be single-line text up to %d bytes",
			ErrPushInvalid,
			maxMergeRequestTitleBytes,
		)
	}
	req.AuthorName = sanitizeGitIdentity(req.AuthorName, "DurpDeploy")
	req.AuthorEmail = sanitizeGitIdentity(
		req.AuthorEmail,
		"durpdeploy@localhost",
	)
	return nil
}

func hasControlChar(s string) bool {
	return strings.ContainsFunc(s, func(r rune) bool {
		return r < ' ' || r == 0x7f
	})
}

func sanitizeGitIdentity(value, fallback string) string {
	clean := strings.Map(func(r rune) rune {
		if r < ' ' || r == 0x7f || r == '<' || r == '>' {
			return -1
		}
		return r
	}, strings.TrimSpace(value))
	if clean == "" {
		return fallback
	}
	return truncateUTF8(clean, 128)
}

func truncateUTF8(s string, maxBytes int) string {
	if len(s) <= maxBytes {
		return s
	}
	cut := maxBytes
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut]
}

// PushExport commits exported project steps onto a new branch off Source.Branch
// in a temporary bare repository without checking out a working tree or running
// repository hooks, then pushes it via the private loopback TLS relay.
func PushExport(
	ctx context.Context,
	transport http.RoundTripper,
	steps []stepdefinition.Definition,
	req PushRequest,
) (PushResult, error) {
	if err := req.normalize(); err != nil {
		return PushResult{}, err
	}
	folder := req.Source.Folder
	if folder == "" {
		folder = DefaultFolder
	}
	files, err := exportFiles(folder, steps)
	if err != nil {
		return PushResult{}, err
	}
	repoFiles := make(map[string][]byte, len(files))
	for relPath, content := range files {
		fullPath := relPath
		if folder != "." {
			fullPath = path.Join(folder, relPath)
		}
		repoFiles[fullPath] = []byte(content)
	}
	replaceFolders := ExportReplaceFolders(folder, files)
	var preservePaths []string
	if folder != "." {
		preservePaths = []string{"*/argocd.yaml", path.Join(folder, "runbooks")}
	}
	return PushFiles(
		ctx,
		transport,
		repoFiles,
		replaceFolders,
		preservePaths,
		req,
	)
}

// PushFiles commits repository-relative files onto a new branch off
// req.Source.Branch in a temporary bare repository without checking out a
// working tree or running repository hooks, then pushes via the loopback TLS
// relay. Tracked entries under replaceFolders are cleared before staging files,
// except for paths and subtrees listed in preservePaths.
func PushFiles(
	ctx context.Context,
	transport http.RoundTripper,
	files map[string][]byte,
	replaceFolders []string,
	preservePaths []string,
	req PushRequest,
) (PushResult, error) {
	if err := req.normalize(); err != nil {
		return PushResult{}, err
	}
	if len(files) == 0 {
		return PushResult{}, fmt.Errorf(
			"%w: no files to export",
			ErrPushInvalid,
		)
	}
	for fullPath := range files {
		if !validPath(fullPath) {
			return PushResult{}, fmt.Errorf(
				"%w: invalid export path %q",
				ErrPushInvalid,
				fullPath,
			)
		}
	}
	for _, folder := range replaceFolders {
		if !validPath(folder) {
			return PushResult{}, fmt.Errorf(
				"%w: invalid replace folder %q",
				ErrPushInvalid,
				folder,
			)
		}
	}
	for _, preserve := range preservePaths {
		if !validPath(preserve) {
			return PushResult{}, fmt.Errorf(
				"%w: invalid preserve path %q",
				ErrPushInvalid,
				preserve,
			)
		}
	}
	ctx, cancel := context.WithTimeout(ctx, 45*time.Second)
	defer cancel()

	dir, err := os.MkdirTemp("", "durpdeploy-git-push-")
	if err != nil {
		return PushResult{}, err
	}
	command := remoteGit{dir: dir}
	defer func() {
		if !command.cleanupUnconfirmed {
			_ = os.RemoveAll(dir)
		}
	}()
	if err := prepareRemoteGit(&command); err != nil {
		return PushResult{}, err
	}
	remote, err := url.Parse(req.Source.RepositoryURL)
	if err != nil || remote.Scheme != "https" {
		return PushResult{}, fmt.Errorf(
			"%w: repository_url must be HTTPS",
			ErrPushInvalid,
		)
	}
	access := rand.Text()
	relay, stop, err := startGitRelay(
		ctx, remote, transport, command.caFile, req.Credential, access, true,
	)
	if err != nil {
		return PushResult{}, err
	}
	defer stop()
	if err := writeRelayConfig(&command, relay, access); err != nil {
		return PushResult{}, err
	}

	baseSHA, err := resolvePushBaseAndCheckTarget(
		ctx, &command, relay, req.Source.Branch, req.TargetBranch,
	)
	if err != nil {
		return PushResult{}, err
	}

	commitSHA, err := buildExportCommit(
		ctx,
		&command,
		relay,
		baseSHA,
		req,
		files,
		replaceFolders,
		preservePaths,
	)
	if err != nil {
		return PushResult{}, err
	}

	mrStatus := "skipped"
	usePushOptions := false
	if req.CreateMergeRequest {
		supported, err := probeReceivePushOptions(
			ctx, transport, remote, req.Credential,
		)
		if err != nil {
			return PushResult{}, err
		}
		if supported {
			usePushOptions = true
			mrStatus = "requested"
		} else {
			mrStatus = "unsupported"
		}
	}

	pushArgs := []string{"push"}
	if usePushOptions {
		pushArgs = append(
			pushArgs,
			"-o", "merge_request.create",
			"-o", "merge_request.target="+req.Source.Branch,
			"-o", "merge_request.title="+req.MergeRequestTitle,
		)
	}
	targetRef := "refs/heads/" + req.TargetBranch
	pushArgs = append(
		pushArgs,
		"--force-with-lease="+targetRef+":",
		"--",
		relay,
		commitSHA+":"+targetRef,
	)
	_, stderr, err := command.runWithIO(
		ctx,
		nil,
		4096,
		32<<10,
		nil,
		pushArgs...)
	if err != nil {
		lower := strings.ToLower(string(stderr))
		if strings.Contains(lower, "stale info") ||
			strings.Contains(lower, "already exists") {
			return PushResult{}, fmt.Errorf(
				"%w: branch %q already exists",
				ErrBranchExists,
				req.TargetBranch,
			)
		}
		return PushResult{}, fmt.Errorf(
			"%w: remote repository rejected the push",
			ErrPushFailed,
		)
	}
	var mrURL string
	if usePushOptions {
		mrURL = extractMergeRequestURL(stderr, remote)
		if mrURL != "" {
			mrStatus = "created"
		}
	}
	return PushResult{
		RepositoryURL:      req.Source.RepositoryURL,
		BaseBranch:         req.Source.Branch,
		Branch:             req.TargetBranch,
		CommitSHA:          commitSHA,
		MergeRequestURL:    mrURL,
		MergeRequestStatus: mrStatus,
	}, nil
}

func prepareRemoteGit(command *remoteGit) error {
	absolute, err := filepath.Abs(command.dir)
	if err != nil {
		return err
	}
	command.dir, err = filepath.EvalSymlinks(absolute)
	if err != nil {
		return err
	}
	command.ceiling = filepath.Dir(command.dir)
	if strings.Contains(command.ceiling, ":") {
		return errors.New("git temporary directory path contains a colon")
	}
	git, err := exec.LookPath("git")
	if err != nil {
		return errors.New("git is unavailable on the server")
	}
	command.bin = git
	command.caFile = filepath.Join(command.dir, "relay.pem")
	command.configFile = filepath.Join(command.dir, "relay.config")
	return nil
}

func writeRelayConfig(command *remoteGit, relay, access string) error {
	config := fmt.Sprintf("[http %q]\n\textraHeader = %q\n",
		relay, relayAccessHeader+": "+access)
	return os.WriteFile(command.configFile, []byte(config), 0600)
}

func resolvePushBaseAndCheckTarget(
	ctx context.Context,
	command *remoteGit,
	relay, baseBranch, targetBranch string,
) (string, error) {
	targetRef := "refs/heads/" + targetBranch
	existingTarget, err := command.run(
		ctx, 64<<10, "ls-remote", "--heads", "--", relay, targetRef,
	)
	if err != nil {
		return "", fmt.Errorf(
			"%w: cannot contact remote repository",
			ErrPushFailed,
		)
	}
	if _, exists := findExactAdvertisedRef(existingTarget, targetRef); exists {
		return "", fmt.Errorf(
			"%w: branch %q already exists",
			ErrBranchExists,
			targetBranch,
		)
	}
	baseRef := "refs/heads/" + baseBranch
	raw, err := command.run(
		ctx,
		64<<10,
		"ls-remote",
		"--exit-code",
		"--heads",
		"--",
		relay,
		baseRef,
	)
	sha, ok := findExactAdvertisedRef(raw, baseRef)
	if err != nil || !ok {
		return "", fmt.Errorf(
			"%w: branch %q not found on remote",
			ErrBaseBranchMissing,
			baseBranch,
		)
	}
	return sha, nil
}

func buildExportCommit(
	ctx context.Context,
	command *remoteGit,
	relay, baseSHA string,
	req PushRequest,
	files map[string][]byte,
	replaceFolders []string,
	preservePaths []string,
) (string, error) {
	format := "sha1"
	if len(baseSHA) == 64 {
		format = "sha256"
	}
	if _, err := command.run(ctx, 1024, "init", "--bare", "--template=",
		"--object-format="+format, "repo"); err != nil {
		return "", fmt.Errorf(
			"%w: cannot initialize temporary Git storage",
			ErrPushFailed,
		)
	}
	command.dir = filepath.Join(command.dir, "repo")
	if _, err := command.run(ctx, 1024, "fetch", "--depth=1", "--no-tags",
		"--no-recurse-submodules", "--", relay, baseSHA); err != nil {
		return "", fmt.Errorf(
			"%w: cannot fetch configured base branch",
			ErrPushFailed,
		)
	}
	if _, err := command.run(ctx, 128, "cat-file", "-e", baseSHA+"^{commit}"); err != nil {
		return "", fmt.Errorf(
			"%w: base revision is not a Git commit",
			ErrPushFailed,
		)
	}
	baseTreeBytes, err := command.run(
		ctx, 128, "rev-parse", baseSHA+"^{tree}",
	)
	if err != nil {
		return "", fmt.Errorf("%w: cannot resolve base tree", ErrPushFailed)
	}
	baseTree := strings.TrimSpace(string(baseTreeBytes))
	if _, err := command.run(ctx, 1024, "read-tree", baseSHA); err != nil {
		return "", fmt.Errorf("%w: cannot load base tree", ErrPushFailed)
	}
	if req.ValidateBase != nil {
		if err := req.ValidateBase(
			&CommitReader{ctx: ctx, git: command, sha: baseSHA},
		); err != nil {
			return "", err
		}
	}
	baseExec := readBaseExecutablePaths(
		ctx,
		command,
		slices.Sorted(maps.Keys(files)),
	)
	for _, folder := range replaceFolders {
		existing, err := command.run(
			ctx, 1<<20, "ls-files", "-z", "--", folder,
		)
		if err != nil {
			return "", fmt.Errorf(
				"%w: cannot inspect existing manifest folder",
				ErrPushFailed,
			)
		}
		if len(existing) == 0 {
			continue
		}
		zeroOID := strings.Repeat("0", len(baseSHA))
		var removals bytes.Buffer
		for entry := range bytes.SplitSeq(existing, []byte{0}) {
			if len(entry) == 0 {
				continue
			}
			if isPreservedPath(string(entry), preservePaths, replaceFolders) {
				continue
			}
			removals.WriteString("0 ")
			removals.WriteString(zeroOID)
			removals.WriteByte('\t')
			removals.Write(entry)
			removals.WriteByte(0)
		}
		if removals.Len() == 0 {
			continue
		}
		if _, _, err := command.runWithIO(
			ctx, &removals, 1024, 0, nil,
			"update-index", "-z", "--index-info",
		); err != nil {
			return "", fmt.Errorf(
				"%w: cannot replace existing manifest folder",
				ErrPushFailed,
			)
		}
	}
	for _, fullPath := range slices.Sorted(maps.Keys(files)) {
		if isPreservedPath(fullPath, preservePaths, replaceFolders) {
			continue
		}
		oidBytes, _, err := command.runWithIO(
			ctx, bytes.NewReader(files[fullPath]), 128, 0, nil,
			"hash-object", "-w", "--stdin",
		)
		if err != nil {
			return "", fmt.Errorf(
				"%w: cannot stage exported file %q",
				ErrPushFailed,
				fullPath,
			)
		}
		oid := strings.TrimSpace(string(oidBytes))
		mode := "100644"
		if baseExec[fullPath] {
			mode = "100755"
		}
		if _, err := command.run(
			ctx, 256, "update-index", "--add", "--cacheinfo",
			mode+","+oid+","+fullPath,
		); err != nil {
			return "", fmt.Errorf(
				"%w: cannot index exported file %q",
				ErrPushFailed,
				fullPath,
			)
		}
	}
	newTreeBytes, err := command.run(ctx, 128, "write-tree")
	if err != nil {
		return "", fmt.Errorf("%w: cannot write Git tree", ErrPushFailed)
	}
	newTree := strings.TrimSpace(string(newTreeBytes))
	if newTree == baseTree {
		return "", ErrNoExportChanges
	}
	identityEnv := []string{
		"GIT_AUTHOR_NAME=" + req.AuthorName,
		"GIT_AUTHOR_EMAIL=" + req.AuthorEmail,
		"GIT_COMMITTER_NAME=" + req.AuthorName,
		"GIT_COMMITTER_EMAIL=" + req.AuthorEmail,
	}
	commitBytes, _, err := command.runWithIO(
		ctx, nil, 128, 0, identityEnv,
		"commit-tree", newTree, "-p", baseSHA, "-m", req.CommitMessage,
	)
	if err != nil {
		return "", fmt.Errorf("%w: cannot create Git commit", ErrPushFailed)
	}
	commitSHA := strings.TrimSpace(string(commitBytes))
	if (provenance.Source{CommitSHA: commitSHA}).Validate() != nil {
		return "", fmt.Errorf("%w: invalid commit hash", ErrPushFailed)
	}
	return commitSHA, nil
}

func probeReceivePushOptions(
	ctx context.Context,
	transport http.RoundTripper,
	remote *url.URL,
	credential HTTPSCredential,
) (bool, error) {
	destination := *remote
	destination.RawPath = strings.TrimRight(destination.EscapedPath(), "/") +
		"/info/refs"
	var err error
	destination.Path, err = url.PathUnescape(destination.RawPath)
	if err != nil {
		return false, fmt.Errorf("%w: invalid repository path", ErrPushFailed)
	}
	destination.RawQuery = "service=git-receive-pack"
	req, err := http.NewRequestWithContext(
		ctx, http.MethodGet, destination.String(), nil,
	)
	if err != nil {
		return false, fmt.Errorf(
			"%w: invalid push probe request",
			ErrPushFailed,
		)
	}
	req.Header.Set("Accept-Encoding", "identity")
	if credential.Username != "" {
		req.SetBasicAuth(credential.Username, credential.Password)
	}
	resp, err := transport.RoundTrip(req)
	if err != nil {
		return false, fmt.Errorf("%w: Git server unavailable", ErrPushFailed)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode == http.StatusUnauthorized ||
		resp.StatusCode == http.StatusForbidden {
		return false, fmt.Errorf(
			"%w: Git server rejected write credentials",
			ErrPushFailed,
		)
	}
	encoding := strings.TrimSpace(strings.Join(
		resp.Header.Values("Content-Encoding"), ",",
	))
	if resp.StatusCode != http.StatusOK || resp.Uncompressed ||
		resp.ContentLength > maxReceiveProbeBytes ||
		(encoding != "" && !strings.EqualFold(encoding, "identity")) {
		return false, fmt.Errorf(
			"%w: Git server refused push capability check",
			ErrPushFailed,
		)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxReceiveProbeBytes+1))
	if err != nil || len(body) > maxReceiveProbeBytes {
		return false, fmt.Errorf(
			"%w: Git server capability response exceeded limit",
			ErrPushFailed,
		)
	}
	return advertiseSupportsPushOptions(body), nil
}

func advertiseSupportsPushOptions(body []byte) bool {
	// Smart HTTP git-receive-pack advertises capabilities after the first NUL byte.
	_, rest, found := bytes.Cut(body, []byte{0})
	if !found {
		return false
	}
	capLine, _, _ := bytes.Cut(rest, []byte("\n"))
	return slices.Contains(strings.Fields(string(capLine)), "push-options")
}

func extractMergeRequestURL(stderr []byte, remote *url.URL) string {
	for line := range strings.Lines(string(stderr)) {
		trimmed := strings.TrimSpace(line)
		if !strings.HasPrefix(trimmed, "remote:") {
			continue
		}
		for field := range strings.FieldsSeq(trimmed) {
			candidate := strings.TrimRight(field, ".,);]>")
			if !strings.HasPrefix(candidate, "https://") {
				continue
			}
			parsed, err := url.Parse(candidate)
			if err != nil || parsed.Scheme != "https" ||
				parsed.User != nil || parsed.RawQuery != "" ||
				parsed.Fragment != "" ||
				!strings.EqualFold(parsed.Host, remote.Host) ||
				!isCreatedMergeRequestPath(parsed.Path) ||
				hasControlChar(candidate) {
				continue
			}
			return parsed.String()
		}
	}
	return ""
}

func isCreatedMergeRequestPath(p string) bool {
	const marker = "/-/merge_requests/"
	idx := strings.Index(p, marker)
	if idx < 0 {
		return false
	}
	rest := p[idx+len(marker):]
	if rest == "" {
		return false
	}
	for i := 0; i < len(rest); i++ {
		if rest[i] < '0' || rest[i] > '9' {
			return false
		}
	}
	return true
}

func readBaseExecutablePaths(
	ctx context.Context,
	command *remoteGit,
	paths []string,
) map[string]bool {
	execPaths := make(map[string]bool)
	const chunkSize = 128
	for start := 0; start < len(paths); start += chunkSize {
		end := min(start+chunkSize, len(paths))
		args := make([]string, 0, 4+(end-start))
		args = append(args, "ls-files", "-s", "-z", "--")
		args = append(args, paths[start:end]...)
		raw, err := command.run(ctx, 1<<20, args...)
		if err != nil || len(raw) == 0 {
			continue
		}
		for entry := range bytes.SplitSeq(raw, []byte{0}) {
			if len(entry) == 0 {
				continue
			}
			meta, repoPath, ok := strings.Cut(string(entry), "\t")
			if ok && repoPath != "" && strings.HasPrefix(meta, "100755 ") {
				execPaths[repoPath] = true
			}
		}
	}
	return execPaths
}

func isPreservedPath(
	entry string,
	preserved []string,
	replaceFolders []string,
) bool {
	for _, p := range preserved {
		if strings.HasPrefix(p, "*/") {
			if isGeneratedAnsibleProjectPath(entry, replaceFolders) {
				continue
			}
			if path.Base(entry) == strings.TrimPrefix(p, "*/") {
				return true
			}
			continue
		}
		if entry == p || strings.HasPrefix(entry, p+"/") {
			return true
		}
	}
	return false
}

func isGeneratedAnsibleProjectPath(
	entry string,
	replaceFolders []string,
) bool {
	for _, folder := range replaceFolders {
		rel, ok := strings.CutPrefix(entry, folder+"/")
		if !ok {
			continue
		}
		parts := strings.Split(rel, "/")
		if len(parts) >= 4 && parts[0] == "steps" &&
			isStepIndexSegment(parts[1]) && parts[2] == "project" {
			return true
		}
	}
	return false
}

func isStepIndexSegment(s string) bool {
	if s == "" {
		return false
	}
	for i := range len(s) {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}
