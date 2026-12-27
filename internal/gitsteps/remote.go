package gitsteps

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/subtle"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"durpdeploy/internal/provenance"
	"durpdeploy/internal/stepdefinition"
)

const (
	maxTransferBytes  = 32 << 20
	contentType       = "Content-Type"
	relayAccessHeader = "X-DurpDeploy-Git-Relay"
)

type Source struct {
	RepositoryURL string `json:"repository_url"`
	Branch        string `json:"branch"`
	Folder        string `json:"folder,omitempty"`
}

// HTTPSCredential is supplied directly to the HTTPS relay.
type HTTPSCredential struct {
	Username string `json:"username,omitempty"`
	Password string `json:"password,omitempty"`
}

func (c HTTPSCredential) Validate() error {
	if c == (HTTPSCredential{}) {
		return nil
	}
	if strings.TrimSpace(c.Username) == "" || c.Password == "" ||
		len(c.Username) > 255 || len(c.Password) > 4096 ||
		strings.Contains(c.Username, ":") ||
		strings.ContainsFunc(c.Username+c.Password, func(r rune) bool {
			return r < ' ' || r == 0x7f
		}) {
		return errors.New(
			"enter a valid Git username and password or access token",
		)
	}
	return nil
}

type RevisionContent struct {
	CommitSHA string
	Steps     []stepdefinition.Definition
}

// TreeEntry describes one regular file blob inside a fetched Git commit.
type TreeEntry struct {
	Path string
	OID  string
	Mode string
}

// CommitReader reads bounded blobs and subtrees from one shallow Git commit
// inside an isolated temporary bare repository.
type CommitReader struct {
	ctx context.Context
	git *remoteGit
	sha string
}

func (r *CommitReader) File(folder, name string, limit int) (string, error) {
	return r.git.file(r.ctx, r.sha, folder, name, limit)
}

// HasFile reports whether a Git tree entry exists at folder/name.
func (r *CommitReader) HasFile(folder, name string) (bool, error) {
	if !validPath(name) {
		return false, fmt.Errorf("%q must be a relative repository path", name)
	}
	full := path.Join(folder, name)
	entry, err := r.git.run(
		r.ctx, len(full)+128, "ls-tree", "-z", r.sha, "--", full,
	)
	if err != nil {
		return false, fmt.Errorf("cannot read Git file %q", full)
	}
	return len(entry) > 0, nil
}

// ErrStepPathDenied reports a step file reference that points into a reserved
// ArgoCD workload directory.
var ErrStepPathDenied = errors.New(
	"step file must not reference ArgoCD workload path",
)

// ReadSteps reads and validates steps.yaml plus its referenced scripts and
// Ansible project bundles from a fetched commit, rejecting any file reference
// or bundle directory that overlaps denyPaths.
func ReadSteps(
	reader *CommitReader,
	folder string,
	denyPaths ...string,
) ([]stepdefinition.Definition, error) {
	if folder == "" {
		folder = DefaultFolder
	}
	return reader.contentFiles(folder, denyPaths).readSteps()
}

func (reader *CommitReader) contentFiles(
	folder string, denyPaths []string,
) *contentFiles {
	return newContentFiles(
		func(name string, limit int) (string, error) {
			full := path.Join(folder, name)
			for _, denied := range denyPaths {
				if denied != "" &&
					(full == denied || strings.HasPrefix(full, denied+"/")) {
					return "", ErrStepPathDenied
				}
			}
			return reader.File(folder, name, limit)
		},
		func(dir string) (map[string]string, error) {
			return readCommitBundle(reader, dir, denyPaths)
		},
	)
}

func readCommitBundle(
	reader *CommitReader,
	dir string,
	denyPaths []string,
) (map[string]string, error) {
	for _, denied := range denyPaths {
		if denied != "" &&
			(dir == denied || strings.HasPrefix(dir, denied+"/") ||
				strings.HasPrefix(denied, dir+"/")) {
			return nil, ErrStepPathDenied
		}
	}
	entries, err := reader.ListTree(
		dir,
		stepdefinition.MaxAnsibleBundleFiles+1,
	)
	if err != nil {
		return nil, err
	}
	if len(entries) == 0 {
		return nil, fmt.Errorf("cannot find Git folder %q", dir)
	}
	files := make(map[string]string, len(entries))
	prefix := dir + "/"
	remaining := stepdefinition.MaxAnsibleBundleTotalBytes
	for _, entry := range entries {
		relPath, ok := strings.CutPrefix(entry.Path, prefix)
		if !ok {
			return nil, fmt.Errorf("%q must be a Git directory", dir)
		}
		if !validPath(relPath) {
			return nil, fmt.Errorf("invalid bundle file path %q", relPath)
		}
		if remaining < 0 {
			return nil, fmt.Errorf(
				"folder %q exceeds %d bytes",
				dir,
				stepdefinition.MaxAnsibleBundleTotalBytes,
			)
		}
		blobLimit := min(MaxFileBytes, remaining)
		data, err := reader.Blob(entry.OID, blobLimit)
		if err != nil {
			return nil, fmt.Errorf(
				"cannot read %q within bundle size limits",
				entry.Path,
			)
		}
		text, err := checkBundleText(entry.Path, data, MaxFileBytes)
		if err != nil {
			return nil, err
		}
		remaining -= len(data)
		files[relPath] = text
	}
	return files, nil
}

func (r *CommitReader) ListTree(
	prefix string,
	maxEntries int,
) ([]TreeEntry, error) {
	if prefix != "." && !validPath(prefix) {
		return nil, fmt.Errorf("%q must be a relative repository path", prefix)
	}
	if maxEntries <= 0 {
		return nil, errors.New("maxEntries must be positive")
	}
	args := []string{"ls-tree", "-r", "-z", r.sha}
	if prefix != "." {
		args = append(args, "--", prefix)
	}
	raw, err := r.git.run(r.ctx, min(maxEntries*512, 2<<20), args...)
	if err != nil {
		return nil, fmt.Errorf("cannot list Git folder %q", prefix)
	}
	var entries []TreeEntry
	for record := range bytes.SplitSeq(raw, []byte{0}) {
		if len(record) == 0 {
			continue
		}
		header, filePath, ok := strings.Cut(string(record), "\t")
		fields := strings.Fields(header)
		if !ok || len(fields) != 3 || !validPath(filePath) {
			return nil, fmt.Errorf("invalid Git tree entry under %q", prefix)
		}
		if (fields[0] != "100644" && fields[0] != "100755") ||
			fields[1] != "blob" {
			return nil, fmt.Errorf(
				"%q must be a regular Git file (symlinks and submodules are not allowed)",
				filePath,
			)
		}
		if len(entries) >= maxEntries {
			return nil, fmt.Errorf(
				"folder %q exceeds the %d file limit",
				prefix,
				maxEntries,
			)
		}
		entries = append(entries, TreeEntry{
			Path: filePath,
			OID:  fields[2],
			Mode: fields[0],
		})
	}
	return entries, nil
}

func (r *CommitReader) Blob(oid string, limit int) ([]byte, error) {
	if oid == "" || (provenance.Source{CommitSHA: oid}).Validate() != nil {
		return nil, errors.New("invalid Git blob object ID")
	}
	data, err := r.git.run(r.ctx, limit+1, "cat-file", "blob", oid)
	if err != nil || len(data) > limit {
		return nil, fmt.Errorf("cannot read Git blob within %d bytes", limit)
	}
	return data, nil
}

func (s Source) Validate() error {
	if s.RepositoryURL == "" || len(s.Branch) == 0 || len(s.Branch) > 255 {
		return errors.New("repository_url and branch are required")
	}
	if !validBranch(s.Branch) {
		return errors.New("branch must be a valid Git branch name")
	}
	if s.Folder != "" && s.Folder != "." && !validPath(s.Folder) {
		return errors.New("folder must be a relative repository path")
	}
	return (provenance.Source{RepositoryURL: s.RepositoryURL}).Validate()
}

func validBranch(branch string) bool {
	// Apply Git's ref-name rules to the suffix of refs/heads/.
	if strings.HasPrefix(branch, "-") ||
		strings.Contains(branch, "..") || strings.Contains(branch, "@{") ||
		strings.HasSuffix(branch, ".") ||
		strings.ContainsAny(branch, " ~^:?*[\\") ||
		strings.ContainsFunc(branch, func(r rune) bool {
			return r < ' ' || r == 0x7f
		}) {
		return false
	}
	for part := range strings.SplitSeq(branch, "/") {
		if part == "" || strings.HasPrefix(part, ".") ||
			strings.HasSuffix(part, ".lock") {
			return false
		}
	}
	return true
}

// Fetch reads one shallow branch revision over HTTPS. It never checks out a
// working tree, runs hooks, or allows Git to access the external network.
func Fetch(
	ctx context.Context,
	transport http.RoundTripper,
	source Source,
	knownSHA string,
	credential HTTPSCredential,
) (RevisionContent, error) {
	folder := source.Folder
	if folder == "" {
		folder = DefaultFolder
	}
	var steps []stepdefinition.Definition
	sha, err := FetchCommit(
		ctx, transport, source, knownSHA, credential,
		func(_ string, reader *CommitReader) error {
			var readErr error
			steps, readErr = ReadSteps(reader, folder)
			return readErr
		},
	)
	return RevisionContent{CommitSHA: sha, Steps: steps}, err
}

// FetchCommit reads one shallow branch commit over HTTPS and invokes read when
// the branch tip differs from knownSHA. It never checks out a working tree,
// runs hooks, or allows Git to access the external network.
func FetchCommit(
	ctx context.Context,
	transport http.RoundTripper,
	source Source,
	knownSHA string,
	credential HTTPSCredential,
	read func(sha string, reader *CommitReader) error,
) (string, error) {
	if err := source.Validate(); err != nil {
		return "", err
	}
	if err := credential.Validate(); err != nil {
		return "", err
	}
	ctx, cancel := context.WithTimeout(ctx, 45*time.Second)
	defer cancel()
	dir, err := os.MkdirTemp("", "durpdeploy-git-")
	if err != nil {
		return "", err
	}
	command := remoteGit{dir: dir}
	defer func() {
		if !command.cleanupUnconfirmed {
			_ = os.RemoveAll(dir)
		}
	}()
	absolute, err := filepath.Abs(dir)
	if err != nil {
		return "", err
	}
	command.dir, err = filepath.EvalSymlinks(absolute)
	if err != nil {
		return "", err
	}
	command.ceiling = filepath.Dir(command.dir)
	if strings.Contains(command.ceiling, ":") {
		return "", errors.New(
			"git temporary directory path contains a colon",
		)
	}
	git, err := exec.LookPath("git")
	if err != nil {
		return "", errors.New("git is unavailable on the server")
	}
	command.bin = git
	ref := "refs/heads/" + source.Branch
	remote, err := url.Parse(source.RepositoryURL)
	if err != nil || remote.Scheme != "https" {
		return "", errors.New("repository_url must be HTTPS")
	}
	command.caFile = filepath.Join(command.dir, "relay.pem")
	access := rand.Text()
	relay, stop, err := startGitRelay(
		ctx, remote, transport, command.caFile, credential, access, false,
	)
	if err != nil {
		return "", err
	}
	defer stop()
	command.configFile = filepath.Join(command.dir, "relay.config")
	// Keep the relay secret out of Git process arguments and environment.
	config := fmt.Sprintf("[http %q]\n\textraHeader = %q\n",
		relay, relayAccessHeader+": "+access)
	if err := os.WriteFile(command.configFile, []byte(config), 0600); err != nil {
		return "", err
	}
	raw, err := command.run(ctx, 64<<10, "ls-remote", "--exit-code",
		"--heads", "--", relay, ref)
	sha, ok := findExactAdvertisedRef(raw, ref)
	if err != nil || !ok {
		return "", errors.New(
			"cannot read the selected Git branch",
		)
	}
	if sha == knownSHA {
		return sha, nil
	}
	format := "sha1"
	if len(sha) == 64 {
		format = "sha256"
	}
	if _, err := command.run(ctx, 1024, "init", "--bare", "--template=",
		"--object-format="+format, "repo"); err != nil {
		return "", errors.New(
			"cannot initialize temporary Git storage",
		)
	}
	command.dir = filepath.Join(command.dir, "repo")
	if _, err := command.run(ctx, 1024, "fetch", "--depth=1", "--no-tags",
		"--no-recurse-submodules", "--", relay, sha); err != nil {
		return "", errors.New(
			"cannot fetch the selected Git commit",
		)
	}
	if _, err := command.run(ctx, 128, "cat-file", "-e", sha+"^{commit}"); err != nil {
		return "", errors.New(
			"the selected revision is not a Git commit",
		)
	}
	if read == nil {
		return sha, nil
	}
	err = read(sha, &CommitReader{ctx: ctx, git: &command, sha: sha})
	if err != nil && ctx.Err() != nil {
		return sha, fmt.Errorf("%w: %w", err, ctx.Err())
	}
	return sha, err
}

func findExactAdvertisedRef(raw []byte, wantRef string) (string, bool) {
	for line := range strings.Lines(string(raw)) {
		trimmed := strings.TrimSuffix(strings.TrimSuffix(line, "\n"), "\r")
		if trimmed == "" {
			continue
		}
		sha, advertisedRef, found := strings.Cut(trimmed, "\t")
		if !found || advertisedRef != wantRef {
			continue
		}
		if sha == "" || (provenance.Source{CommitSHA: sha}).Validate() != nil {
			return "", false
		}
		return sha, true
	}
	return "", false
}

type remoteGit struct {
	bin                string
	dir                string
	ceiling            string
	caFile             string
	configFile         string
	cleanupUnconfirmed bool
}

func (git *remoteGit) run(
	ctx context.Context,
	limit int,
	args ...string,
) ([]byte, error) {
	stdout, _, err := git.runWithIO(ctx, nil, limit, 0, nil, args...)
	return stdout, err
}

func (git *remoteGit) runWithIO(
	ctx context.Context,
	stdin io.Reader,
	stdoutLimit, stderrLimit int,
	extraEnv []string,
	args ...string,
) ([]byte, []byte, error) {
	args = append([]string{
		"--literal-pathspecs", "-c", "core.hooksPath=/dev/null",
		"-c", "protocol.allow=never", "-c", "protocol.https.allow=always",
		"-c", "http.sslCAInfo=" + git.caFile, "-c", "http.sslVerify=true",
		"-c", "protocol.version=2", "-c", "http.followRedirects=false",
		"-c", "fetch.unpackLimit=1", "-c", "fetch.fsckObjects=true",
		"-c", "pack.threads=1",
		"-c", "maintenance.auto=false",
	}, args...)
	bash, err := exec.LookPath("bash")
	if err != nil {
		return nil, nil, errors.New("bash is unavailable on the server")
	}
	// Bound pack processing before the size checks for individual blobs.
	const limits = `ulimit -v 524288 && ulimit -f 65536 && ulimit -t 30 && exec "$@"`
	wrapped := append(
		[]string{"-c", limits, "durpdeploy-git", git.bin},
		args...)
	cmd := exec.CommandContext(ctx, bash, wrapped...)
	cmd.Dir = git.dir
	cmd.Env = append([]string{
		"PATH=" + os.Getenv(
			"PATH",
		), "HOME=" + git.dir, "XDG_CONFIG_HOME=" + git.dir,
		"GIT_CONFIG_GLOBAL=" + git.configFile, "GIT_CONFIG_NOSYSTEM=1",
		"GIT_CEILING_DIRECTORIES=" + git.ceiling,
		"GIT_TERMINAL_PROMPT=0", "LC_ALL=C",
	}, extraEnv...)
	cmd.Stdin = stdin
	cmd.WaitDelay = 2 * time.Second
	output := cappedGitOutput{remaining: stdoutLimit}
	cmd.Stdout = &output
	var stderr truncatedGitOutput
	if stderrLimit > 0 {
		stderr.remaining = stderrLimit
		cmd.Stderr = &stderr
	}
	var complete bool
	complete, err = runGitProcess(cmd)
	if !complete {
		git.cleanupUnconfirmed = true
	}
	return output.buffer.Bytes(), stderr.buffer.Bytes(), err
}

func (git *remoteGit) file(
	ctx context.Context, sha, folder, name string, limit int,
) (string, error) {
	if !validPath(name) {
		return "", fmt.Errorf("%q must be a relative repository path", name)
	}
	full := path.Join(folder, name)
	entry, err := git.run(ctx, len(full)+128, "ls-tree", "-z", sha, "--", full)
	if err != nil || len(entry) == 0 {
		return "", fmt.Errorf("cannot find Git file %q", full)
	}
	header, file, ok := strings.Cut(string(entry), "\t")
	fields := strings.Fields(header)
	if !ok || file != full+"\x00" || len(fields) != 3 ||
		(fields[0] != "100644" && fields[0] != "100755") || fields[1] != "blob" {
		return "", fmt.Errorf("%q must be a regular Git file", full)
	}
	data, err := git.run(ctx, limit+1, "cat-file", "blob", fields[2])
	if err != nil {
		return "", fmt.Errorf("cannot read %q within %d bytes", full, limit)
	}
	return checkText(full, data, limit)
}

type cappedGitOutput struct {
	buffer    bytes.Buffer
	remaining int
}

func (output *cappedGitOutput) Write(data []byte) (int, error) {
	if len(data) > output.remaining {
		return 0, errors.New("git output exceeds its limit")
	}
	output.remaining -= len(data)
	return output.buffer.Write(data)
}

type truncatedGitOutput struct {
	buffer    bytes.Buffer
	remaining int
}

func (output *truncatedGitOutput) Write(data []byte) (int, error) {
	if output.remaining > 0 {
		keep := min(len(data), output.remaining)
		_, _ = output.buffer.Write(data[:keep])
		output.remaining -= keep
	}
	return len(data), nil
}

func startGitRelay(
	ctx context.Context, remote *url.URL, transport http.RoundTripper,
	caFile string, credential HTTPSCredential, access string, allowPush bool,
) (string, func(), error) {
	cert, err := newGitRelayCertificate(caFile)
	if err != nil {
		return "", nil, err
	}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return "", nil, err
	}
	endpoint := "/" + rand.Text()
	relay := &gitRelay{
		remote: remote, transport: transport, endpoint: endpoint,
		credential: credential,
		access:     access,
		allowPush:  allowPush,
		remaining:  maxTransferBytes,
	}
	server := &http.Server{Handler: relay, ReadHeaderTimeout: 3 * time.Second,
		BaseContext: func(net.Listener) context.Context { return ctx },
		TLSConfig: &tls.Config{
			Certificates: []tls.Certificate{cert},
			MinVersion:   tls.VersionTLS12,
		},
	}
	go func() { _ = server.ServeTLS(listener, "", "") }()
	return "https://" + listener.Addr().String() + endpoint,
		func() { _ = server.Close() }, nil
}

// gitRelay exposes only scoped smart Git endpoints against one validated URL.
// The upstream transport enforces destination and certificate checks.
type gitRelay struct {
	remote     *url.URL
	transport  http.RoundTripper
	endpoint   string
	credential HTTPSCredential
	access     string
	allowPush  bool
	mu         sync.Mutex
	remaining  int64
}

func (relay *gitRelay) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	suffix, ok := strings.CutPrefix(r.URL.Path, relay.endpoint)
	refs := suffix == "/info/refs" && r.Method == http.MethodGet &&
		(r.URL.RawQuery == "service=git-upload-pack" ||
			(relay.allowPush && r.URL.RawQuery == "service=git-receive-pack"))
	upload := suffix == "/git-upload-pack" && r.Method == http.MethodPost &&
		r.URL.RawQuery == ""
	receive := relay.allowPush && suffix == "/git-receive-pack" &&
		r.Method == http.MethodPost && r.URL.RawQuery == ""
	key := r.Header.Get(relayAccessHeader)
	if !ok || (!refs && !upload && !receive) || relay.access == "" ||
		subtle.ConstantTimeCompare([]byte(key), []byte(relay.access)) != 1 {
		http.NotFound(w, r)
		return
	}
	destination := *relay.remote
	destination.RawPath = strings.TrimRight(destination.EscapedPath(), "/") +
		suffix
	var err error
	destination.Path, err = url.PathUnescape(destination.RawPath)
	if err != nil {
		http.Error(w, "invalid Git path", http.StatusBadRequest)
		return
	}
	destination.RawQuery = r.URL.RawQuery
	var (
		body        io.Reader
		uploadBytes int64
	)
	if upload || receive {
		limit := int64(64 << 10)
		if receive {
			limit = maxTransferBytes
		}
		payload, err := io.ReadAll(http.MaxBytesReader(w, r.Body, limit))
		if err != nil {
			http.Error(w, "Git request too large", http.StatusBadRequest)
			return
		}
		uploadBytes = int64(len(payload))
		body = bytes.NewReader(payload)
	}
	upstream, err := http.NewRequestWithContext(r.Context(),
		r.Method, destination.String(), body)
	if err != nil {
		http.Error(w, "invalid Git request", http.StatusBadRequest)
		return
	}
	for _, key := range []string{contentType, "Git-Protocol"} {
		if value := r.Header.Get(key); value != "" {
			upstream.Header.Set(key, value)
		}
	}
	if relay.credential.Username != "" {
		upstream.SetBasicAuth(
			relay.credential.Username, relay.credential.Password,
		)
	}
	// Count upstream bytes without transparent HTTP decompression.
	upstream.Header.Set("Accept-Encoding", "identity")
	relay.mu.Lock()
	defer relay.mu.Unlock()
	if uploadBytes > relay.remaining {
		http.Error(w, "Git request too large", http.StatusBadRequest)
		return
	}
	relay.remaining -= uploadBytes
	resp, err := relay.transport.RoundTrip(upstream)
	if err != nil {
		http.Error(w, "Git server unavailable", http.StatusBadGateway)
		return
	}
	defer func() { _ = resp.Body.Close() }()
	relay.copyResponse(w, resp)
}

func (relay *gitRelay) copyResponse(
	w http.ResponseWriter,
	resp *http.Response,
) {
	encoding := strings.TrimSpace(strings.Join(
		resp.Header.Values("Content-Encoding"), ",",
	))
	if resp.StatusCode != http.StatusOK || relay.remaining <= 0 ||
		resp.ContentLength > relay.remaining || resp.Uncompressed ||
		(encoding != "" && !strings.EqualFold(encoding, "identity")) {
		http.Error(
			w,
			"Git server refused a bounded read",
			http.StatusBadGateway,
		)
		return
	}
	w.Header().Set(contentType, resp.Header.Get(contentType))
	if resp.ContentLength >= 0 {
		w.Header().Set("Content-Length", resp.Header.Get("Content-Length"))
	}
	n, err := io.Copy(w, io.LimitReader(resp.Body, relay.remaining))
	relay.remaining -= n
	if err != nil {
		panic(http.ErrAbortHandler)
	}
	if relay.remaining == 0 {
		if extra, _ := io.Copy(io.Discard, io.LimitReader(resp.Body, 1)); extra != 0 {
			panic(http.ErrAbortHandler)
		}
	}
}
