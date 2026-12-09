package cicontract

import (
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"go.yaml.in/yaml/v3"
)

type rule struct {
	If           string  `yaml:"if"`
	When         string  `yaml:"when"`
	Needs        *[]need `yaml:"needs"`
	AllowFailure *bool   `yaml:"allow_failure"`
}

type need struct {
	Job       string `yaml:"job"`
	Artifacts *bool  `yaml:"artifacts"`
	Optional  bool   `yaml:"optional"`
}

func (n *need) UnmarshalYAML(node *yaml.Node) error {
	if node.Kind == yaml.ScalarNode {
		return node.Decode(&n.Job)
	}
	type fields need
	return node.Decode((*fields)(n))
}

type job struct {
	Extends       string    `yaml:"extends"`
	Stage         string    `yaml:"stage"`
	Needs         []need    `yaml:"needs"`
	Dependencies  []string  `yaml:"dependencies"`
	Rules         []rule    `yaml:"rules"`
	Script        []string  `yaml:"script"`
	Cache         yaml.Node `yaml:"cache"`
	AllowFailure  yaml.Node `yaml:"allow_failure"`
	When          string    `yaml:"when"`
	Interruptible *bool     `yaml:"interruptible"`
	ResourceGroup string    `yaml:"resource_group"`
	Environment   struct {
		Name string `yaml:"name"`
	} `yaml:"environment"`
	Parallel struct {
		Matrix []map[string][]string `yaml:"matrix"`
	} `yaml:"parallel"`
	Artifacts struct {
		When     string   `yaml:"when"`
		ExpireIn string   `yaml:"expire_in"`
		Paths    []string `yaml:"paths"`
		Exclude  []string `yaml:"exclude"`
	} `yaml:"artifacts"`
	Variables map[string]string `yaml:"variables"`
}

func (j job) needs(name string) bool {
	return slices.ContainsFunc(j.Needs, func(n need) bool {
		return n.Job == name
	})
}

func (j job) allowsFailure() bool {
	return j.AllowFailure.Kind != 0 &&
		(j.AllowFailure.Tag != "!!bool" || j.AllowFailure.Value != "false")
}

func pipeline(t *testing.T) map[string]job {
	t.Helper()
	jobs := loadPipelineJobs(t)
	resolved := map[string]job{}
	resolving := map[string]bool{}
	var resolve func(string) job
	resolve = func(name string) job {
		if current, ok := resolved[name]; ok {
			return current
		}
		if resolving[name] {
			t.Fatalf("cyclic job inheritance at %s", name)
		}
		current, ok := jobs[name]
		if !ok {
			t.Fatalf("missing job %s", name)
		}
		resolving[name] = true
		if current.Extends == "" {
			resolved[name] = current
			return current
		}
		current = inheritJobFields(current, resolve(current.Extends))
		resolved[name] = current
		return current
	}
	for name := range jobs {
		resolve(name)
	}
	return resolved
}

func loadPipelineJobs(t *testing.T) map[string]job {
	t.Helper()
	paths := []string{"../../.gitlab-ci.yml"}
	includes, err := filepath.Glob("../../.gitlab/ci/*.yml")
	if err != nil {
		t.Fatal(err)
	}
	paths = append(paths, includes...)
	jobs := map[string]job{}
	for _, path := range paths {
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		var nodes map[string]yaml.Node
		if err := yaml.Unmarshal(data, &nodes); err != nil {
			t.Fatal(err)
		}
		for name, node := range nodes {
			if slices.Contains([]string{
				"include", "workflow", "stages", "variables", "default",
			}, name) {
				continue
			}
			var current job
			if err := node.Decode(&current); err != nil {
				t.Fatalf("%s: %v", name, err)
			}
			jobs[name] = current
		}
	}
	return jobs
}

func inheritJobFields(current, parent job) job {
	if current.Rules == nil {
		current.Rules = parent.Rules
	}
	if current.AllowFailure.Kind == 0 {
		current.AllowFailure = parent.AllowFailure
	}
	if current.Needs == nil {
		current.Needs = parent.Needs
	}
	if current.Cache.Kind == 0 {
		current.Cache = parent.Cache
	}
	if current.Interruptible == nil {
		current.Interruptible = parent.Interruptible
	}
	if current.ResourceGroup == "" {
		current.ResourceGroup = parent.ResourceGroup
	}
	if current.Environment.Name == "" {
		current.Environment = parent.Environment
	}
	return current
}

func TestMergeRequestGitDepthPreservesHistoryDependentJobs(t *testing.T) {
	data, err := os.ReadFile("../../.gitlab-ci.yml")
	if err != nil {
		t.Fatal(err)
	}
	type workflowRule struct {
		If        string
		Variables map[string]string
	}
	var config struct {
		Variables map[string]string
		Workflow  struct{ Rules []workflowRule }
	}
	if err := yaml.Unmarshal(data, &config); err != nil {
		t.Fatal(err)
	}
	if config.Variables["GIT_DEPTH"] != "0" {
		t.Fatal("default pipelines must fetch full history")
	}
	mrRule := slices.IndexFunc(
		config.Workflow.Rules,
		func(r workflowRule) bool {
			return r.If == `$CI_PIPELINE_SOURCE == "merge_request_event"`
		},
	)
	if mrRule < 0 ||
		config.Workflow.Rules[mrRule].Variables["GIT_DEPTH"] != "1" {
		t.Fatal("merge request jobs must default to depth one")
	}
	for i, r := range config.Workflow.Rules {
		if _, set := r.Variables["GIT_DEPTH"]; i != mrRule && set {
			t.Errorf("unexpected Git depth override for %s", r.If)
		}
	}
	jobs := pipeline(t)
	for _, name := range []string{
		"version", "images", "lint", "native-server", "security-scan",
		"sonarcloud", "agent-container-docker", "agent-container-podman",
	} {
		if jobs[name].Variables["GIT_DEPTH"] != "0" {
			t.Errorf("%s needs full Git history", name)
		}
	}
}

func TestPublishersRequireSameCommitSecurityAndScannedImages(t *testing.T) {
	jobs := pipeline(t)
	for _, name := range []string{"publish-images", "publish-chart"} {
		current := jobs[name]
		for _, required := range []string{
			"version", "lint", "security-scan", "container-security",
		} {
			if !current.needs(required) {
				t.Errorf("%s can bypass %s", name, required)
			}
		}
		if current.allowsFailure() || current.When == "always" ||
			current.Interruptible == nil || *current.Interruptible ||
			current.Environment.Name != "production" ||
			current.ResourceGroup != "release-publication" {
			t.Errorf("%s violates the protected publication boundary", name)
		}
		if len(current.Rules) != 3 ||
			current.Rules[0] != (rule{
				If: `$HTTPS_SECURITY_ONLY == "true"`, When: "never",
			}) ||
			current.Rules[1] != (rule{
				If:   `$CI_PIPELINE_SOURCE == "web" && $CI_FULL_TESTS == "true"`,
				When: "never",
			}) ||
			!strings.Contains(current.Rules[2].If,
				`CI_COMMIT_REF_PROTECTED == "true"`) ||
			strings.Contains(current.Rules[2].If, "merge_request_event") ||
			strings.Contains(current.Rules[2].If, "schedule") {
			t.Errorf("%s can publish from an untrusted event", name)
		}
	}
	if !jobs["publish-images"].needs("retain-image") ||
		!jobs["publish-chart"].needs("publish-images") {
		t.Fatal("publishers bypass scanned-image or image-publication gates")
	}
}

func TestProtectedMainPublicationWaitsForValidation(t *testing.T) {
	jobs := pipeline(t)
	gate := jobs["main-test-gate"]
	e2e := jobs["e2e"]
	if gate.Stage != "gate" || gate.Needs != nil || gate.allowsFailure() ||
		gate.Dependencies == nil || len(gate.Dependencies) != 0 ||
		gate.Artifacts.Paths == nil || len(gate.Artifacts.Paths) != 0 ||
		len(gate.Rules) != 1 || len(e2e.Rules) < 2 ||
		gate.Rules[0] != e2e.Rules[1] {
		t.Fatal("main publication gate must wait for default-branch tests")
	}
	if !slices.ContainsFunc(jobs["publish-images"].Needs, func(n need) bool {
		return n.Job == "main-test-gate" && n.Optional &&
			n.Artifacts != nil && !*n.Artifacts
	}) {
		t.Fatal("publication must consume the main validation gate if present")
	}
}

func TestImageRetentionUsesPublicationRules(t *testing.T) {
	jobs := pipeline(t)
	retention := jobs["retain-image"].Rules
	publication := jobs["publish-images"].Rules
	if !slices.Equal(retention, publication) {
		t.Fatal("image retention must run exactly when images can be published")
	}
}

func TestReleasePageWaitsForPublicationOnProtectedMainPushes(t *testing.T) {
	current := pipeline(t)["release-page"]
	if current.Stage != "release" || len(current.Needs) != 0 ||
		current.Interruptible == nil || *current.Interruptible ||
		current.ResourceGroup != "release-publication" ||
		current.Environment.Name != "" || current.allowsFailure() ||
		current.When == "always" {
		t.Fatal(
			"release pages must wait for publication without production secrets",
		)
	}
	if !slices.Equal(current.Dependencies, []string{"version"}) {
		t.Fatal("release pages must download only version metadata")
	}
	if len(current.Rules) != 1 || current.Rules[0].If !=
		`$CI_PIPELINE_SOURCE == "push" && `+
			`$CI_COMMIT_REF_PROTECTED == "true" && `+
			`$CI_COMMIT_BRANCH == $CI_DEFAULT_BRANCH` {
		t.Fatal(
			"release pages must run only on protected default-branch pushes",
		)
	}
	data, err := os.ReadFile("../../.gitlab-ci.yml")
	if err != nil {
		t.Fatal(err)
	}
	var root struct {
		Stages   []string
		Workflow struct {
			Rules []struct {
				If   string
				When string
			}
		}
	}
	if err := yaml.Unmarshal(data, &root); err != nil {
		t.Fatal(err)
	}
	if slices.Index(root.Stages, "release") <=
		slices.Index(root.Stages, "publish") {
		t.Fatal("release pages must follow image and chart publication")
	}
	first := root.Workflow.Rules[0]
	if first.When != "never" || first.If !=
		`$CI_COMMIT_TAG =~ /^v0\.0\.0-dev\.[0-9]+\+g[0-9a-f]{12}$/` {
		t.Fatal("automatic release tags must not start duplicate pipelines")
	}
}

func TestMergeRequestJobsBlockPipeline(t *testing.T) {
	jobs := pipeline(t)
	regular := []rule{
		{If: `$CI_PIPELINE_SOURCE == "merge_request_event"`},
		{If: `$CI_PIPELINE_SOURCE == "push" && ` +
			`$CI_COMMIT_BRANCH == $CI_DEFAULT_BRANCH && ` +
			`$CI_COMMIT_REF_PROTECTED == "true" && $CI_COMMIT_TAG == null && ` +
			`$CI_PROJECT_PATH == "durfy/apps/durpdeploy"`},
		{If: `$CI_FULL_TESTS == "true" && ` +
			`($CI_PIPELINE_SOURCE == "web" || $CI_PIPELINE_SOURCE == "schedule")`},
	}
	for _, name := range []string{"e2e", "native-server", "argocd-stock"} {
		if !slices.Equal(jobs[name].Rules, regular) {
			t.Errorf("%s must validate merge requests and main pushes", name)
		}
	}
	extended := []rule{
		{If: `$CI_PIPELINE_SOURCE == "merge_request_event" && ` +
			`$CI_MERGE_REQUEST_LABELS =~ /(^|,)full-ci(,|$)/`},
		regular[1],
		{If: `$CI_FULL_TESTS == "true" && ` +
			`($CI_PIPELINE_SOURCE == "web" || $CI_PIPELINE_SOURCE == "schedule")`},
	}
	for _, name := range []string{
		"dev-stacks", "existing-server-e2e", "backup-restore", "database-tls",
		"agent-rollout", "agent-rollout-gate", "package-browser",
		"package-browser-agents",
		"package-browser-resources", "browser-test-binary",
		"artifact-stress", "artifact-stress-large-bundle", "mobile-browser",
		"backup-restore-server",
		"agent-test-binaries",
		"auth-mfa-sqlite", "agent-smoke", "agent-image", "agent-container-docker",
		"agent-container-podman",
	} {
		if !slices.Equal(jobs[name].Rules, extended) {
			t.Errorf("%s must run in extended tests and on main pushes", name)
		}
	}
	for _, name := range []string{"fuzz", "pre-commit"} {
		if !slices.Contains(jobs[name].Rules, regular[1]) {
			t.Errorf("%s must run on main pushes", name)
		}
	}
	for _, name := range []string{
		"e2e", "coverage", "coverage-handlers", "pre-commit",
	} {
		if jobs[name].allowsFailure() || !jobs[name].needs("lint") {
			t.Errorf("%s must be a blocking test after lint", name)
		}
	}
}

func TestPipelineFailurePolicies(t *testing.T) {
	jobs := pipeline(t)
	var podmanPolicy struct {
		ExitCodes int `yaml:"exit_codes"`
	}
	policy := jobs["agent-container-podman"].AllowFailure
	if policy.Kind != yaml.MappingNode || len(policy.Content) != 2 ||
		policy.Decode(&podmanPolicy) != nil || podmanPolicy.ExitCodes != 77 {
		t.Fatal("only the disabled user-namespace preflight may allow failure")
	}
	for _, name := range []string{
		"retain-image", "security-scan", "container-security",
	} {
		if jobs[name].allowsFailure() || jobs[name].When == "always" {
			t.Errorf("%s must block pipeline success", name)
		}
	}
}

func TestPipelineDependenciesExist(t *testing.T) {
	jobs := pipeline(t)
	for name, current := range jobs {
		for _, dependency := range current.Needs {
			if _, ok := jobs[dependency.Job]; !ok {
				t.Errorf("%s needs missing job %s", name, dependency.Job)
			}
		}
	}
}

func TestServerE2EScenariosRunOnceAcrossJobs(t *testing.T) {
	command := regexp.MustCompile(`(?m)^\s*` +
		`(?:DURPDEPLOY_RUNBOOK_BROWSER_E2E=1\s+)?` +
		`bash (?:\./)?scripts/e2e_server_containers\.sh` +
		`(?:[ \t]+([a-z-]+))?[ \t]*$`)
	owners := map[string]string{}
	jobs := pipeline(t)
	for name, current := range jobs {
		scenarios := command.FindAllStringSubmatch(
			strings.Join(current.Script, "\n"), -1,
		)
		if len(scenarios) > 1 {
			t.Errorf("%s serializes independent server scenarios", name)
		}
		for _, match := range scenarios {
			scenario := match[1]
			checkServerE2EScenario(t, name, current, scenario, match[0])
			if previous, ok := owners[scenario]; ok {
				t.Errorf("%s repeats %s from %s", name, scenario, previous)
			}
			owners[scenario] = name
		}
	}
	for _, scenario := range []string{"existing-server", "container"} {
		if _, ok := owners[scenario]; !ok {
			t.Errorf("missing server E2E scenario %s", scenario)
		}
	}
	if !slices.Contains(
		jobs["dev-stacks"].Script, "bash scripts/e2e_parallel_test.sh",
	) {
		t.Fatal("development stacks must verify native server isolation")
	}
}

func checkServerE2EScenario(
	t *testing.T, name string, current job, scenario, command string,
) {
	t.Helper()
	if !slices.Contains([]string{
		"existing-server", "container",
	}, scenario) {
		t.Fatalf("%s runs an unknown or combined scenario %q", name, scenario)
	}
	if current.allowsFailure() {
		t.Errorf("%s must block failures", name)
	}
	if scenario == "existing-server" {
		if !current.needs("native-server") ||
			!current.needs("browser-test-binary") {
			t.Errorf("%s must use the shared native and browser binaries", name)
		}
		return
	}
	if !current.needs("images") {
		t.Errorf("%s must use the scanned image", name)
	}
	if !strings.Contains(command, "DURPDEPLOY_RUNBOOK_BROWSER_E2E=1") {
		t.Errorf("%s omits the runbook browser checks", name)
	}
}

func TestServerE2ERejectsInvalidSelection(t *testing.T) {
	for _, args := range [][]string{{"unknown"}, {""}, {"host", "container"}} {
		cmd := exec.Command("bash", append([]string{
			"../../scripts/e2e_server_containers.sh",
		}, args...)...)
		cmd.Env = append(os.Environ(), "GITLAB_CI=true")
		output, err := cmd.CombinedOutput()
		if exit, ok := err.(*exec.ExitError); !ok || exit.ExitCode() != 2 {
			t.Fatalf("args=%q: want selection error, got %v: %s",
				args, err, output)
		}
		if !strings.Contains(string(output), "E2E scenario") {
			t.Fatalf("args=%q: selection was not validated: %s", args, output)
		}
	}
}

func TestEvidenceRetentionAndAMD64Coverage(t *testing.T) {
	jobs := pipeline(t)
	for name, expiry := range map[string]string{
		"images": "4 hours", "security-scan": "7 days",
		"container-security": "7 days",
	} {
		current := jobs[name]
		rulesValid := slices.Equal(current.Rules, []rule{
			{
				If:   `$HTTPS_SECURITY_ONLY == "true" || $CI_RESILIENCE_ONLY == "true"`,
				When: "never",
			},
			{When: "on_success"},
		})
		if name == "images" {
			rules := current.Rules
			rulesValid = len(rules) == 2 &&
				current.Needs != nil && len(current.Needs) == 0 &&
				rules[0] == (rule{If: `$CI_PIPELINE_SOURCE == "merge_request_event"`}) &&
				rules[1].If == "" && rules[1].When == "on_success" &&
				rules[1].AllowFailure == nil && rules[1].Needs != nil &&
				slices.Equal(*rules[1].Needs, []need{{Job: "version"}})
		}
		if current.allowsFailure() || current.Artifacts.When != "always" ||
			current.Artifacts.ExpireIn != expiry || !rulesValid {
			t.Errorf("%s must block and retain evidence when enabled", name)
		}
	}
	retained := jobs["retain-image"].Artifacts
	if retained.When != "on_success" || retained.ExpireIn != "4 hours" ||
		!slices.Contains(retained.Paths, "artifacts/built-image-amd64/") {
		t.Fatal("only successful scans can produce promotion artifacts")
	}
	data, err := os.ReadFile("../../scripts/ci_image.sh")
	if err != nil {
		t.Fatal(err)
	}
	script := string(data)
	if !strings.Contains(script, "--platform linux/amd64") ||
		strings.Contains(script, "arm64") ||
		strings.Index(script, "container_scan.sh image") >
			strings.Index(script, `mv "$private/image.tar"`) {
		t.Fatal("promotion must follow the AMD64 scan")
	}
}

func TestResilienceCalibrationRunsOnlyWhenSelected(t *testing.T) {
	jobs := pipeline(t)
	calibration := jobs["resilience-calibration"]
	for _, fixture := range []struct {
		source, selection string
		want              bool
	}{
		{"push", "", false},
		{"web", "", false},
		{"schedule", "", false},
		{"web", "true", true},
		{"schedule", "true", true},
		{"push", "true", false},
	} {
		env := []string{"CI_PIPELINE_SOURCE=" + fixture.source,
			"CI_RESILIENCE_ONLY=" + fixture.selection}
		if got := rulesEnabled(t, calibration.Rules, env); got != fixture.want {
			t.Errorf("source=%s selection=%s: enabled=%t, want %t",
				fixture.source, fixture.selection, got, fixture.want)
		}
		if fixture.want {
			for _, name := range []string{
				"transport-security", "security-scan", "container-security",
			} {
				if rulesEnabled(t, jobs[name].Rules, env) {
					t.Errorf("isolated calibration enabled %s", name)
				}
			}
		}
	}
	rules := calibration.Rules
	if len(rules) != 2 || rules[1].When != "on_success" ||
		rules[1].AllowFailure == nil || *rules[1].AllowFailure ||
		calibration.Environment.Name != "" ||
		calibration.ResourceGroup != "resilience-calibration" {
		t.Fatal("calibration must be isolated, serialized, and blocking")
	}
}

func TestArtifactDownloadsOnlyReachConsumers(t *testing.T) {
	const browserBinary = "browser-test-binary"
	const nativeBinary = "native-server"
	jobs := pipeline(t)
	consumers := map[string][]string{
		".built-app-test":        {"version", "images"},
		".native-app-test":       {nativeBinary},
		"e2e":                    {"version", "images"},
		"auth-mfa-sqlite":        {nativeBinary},
		"dev-stacks":             {"version", "images"},
		"argocd-stock":           {nativeBinary},
		"existing-server-e2e":    {nativeBinary, browserBinary},
		"backup-restore":         {browserBinary, "backup-restore-server"},
		"database-tls":           {browserBinary},
		"artifact-stress":        {browserBinary},
		"agent-container-docker": {"agent-image", "agent-test-binaries"},
		"agent-container-podman": {"agent-image", "agent-test-binaries"},
		"agent-rollout":          {browserBinary},
		"agent-smoke":            {nativeBinary, "agent-image"},
		".agent-canary-runtime":  {"agent-canary-server"},
		"agent-canary-main":      {"agent-canary-server"},
		"agent-canary-pinned":    {"agent-canary-server"},
		"retain-image":           {"images"},
		"publish-images":         {"version", "retain-image"},
		"publish-chart":          {"version"},
		"coverage-api": {
			"coverage-test-binaries",
			"ansible-test-image",
		},
		"coverage-repository":       {"coverage-test-binaries"},
		"coverage-handlers":         {"coverage-handler-binaries"},
		"coverage-migrations":       {"coverage-handler-binaries"},
		".package-browser":          {browserBinary},
		"package-browser":           {browserBinary},
		"package-browser-resources": {browserBinary, "ansible-test-image"},
		"sonarcloud": {
			"coverage", "coverage-api", "coverage-handlers", "coverage-repository",
			"coverage-migrations",
		},
	}
	for name, current := range jobs {
		for _, dependency := range current.Needs {
			want := slices.Contains(consumers[name], dependency.Job)
			actual := dependency.Artifacts == nil || *dependency.Artifacts
			if actual != want {
				t.Errorf("%s downloads %s: got %t, want %t",
					name, dependency.Job, actual, want)
			}
		}
	}
}

func TestCoverageBuildPublishesOnlyTestBinaries(t *testing.T) {
	jobs := pipeline(t)
	producer := jobs["coverage-test-binaries"]
	if producer.Stage != "prepare" || len(producer.Needs) != 0 ||
		producer.Cache.Kind != 0 || producer.allowsFailure() ||
		producer.Artifacts.When != "on_success" ||
		producer.Artifacts.ExpireIn != "4 hours" ||
		!slices.Equal(producer.Artifacts.Paths, []string{
			"artifacts/coverage-bin/api.test",
			"artifacts/coverage-bin/repository.test",
		}) {
		t.Fatal(
			"coverage preparation must publish only short-lived test binaries",
		)
	}
	for name, current := range jobs {
		if name != "fuzz" && name != "lint" && name != "sonarcloud" &&
			current.Cache.Kind == yaml.MappingNode {
			t.Errorf("%s must use the CI image's Go dependency cache", name)
		}
	}
}

func TestPackageBrowserShardsDownloadBinariesAndKeepEvidence(t *testing.T) {
	jobs := pipeline(t)
	producer := jobs["browser-test-binary"]
	if producer.Stage != "prepare" || len(producer.Needs) != 0 ||
		producer.Cache.Kind != 0 || producer.allowsFailure() ||
		producer.Artifacts.When != "on_success" ||
		producer.Artifacts.ExpireIn != "4 hours" ||
		!slices.Equal(
			producer.Artifacts.Paths,
			[]string{"artifacts/browser-bin/api.test"},
		) {
		t.Fatal(
			"browser preparation must publish only its short-lived test binary",
		)
	}
	for _, name := range []string{"package-browser", "package-browser-resources"} {
		browser := jobs[name]
		if browser.allowsFailure() || !browser.needs("lint") ||
			!browser.needs("browser-test-binary") ||
			browser.Cache.Kind != yaml.SequenceNode ||
			len(browser.Cache.Content) != 0 {
			t.Errorf("%s must load the binary and skip cache restore", name)
		}
	}
	if !jobs["package-browser-resources"].needs("ansible-test-image") {
		t.Fatal("the resources browser job must load the shared Ansible image")
	}
	evidence := jobs[".package-browser"].Artifacts
	if evidence.When != "always" ||
		!slices.Equal(evidence.Paths, []string{"artifacts/"}) ||
		!slices.Equal(evidence.Exclude, []string{
			"artifacts/browser-bin/**/*",
			"artifacts/ansible-test-image/**/*",
		}) {
		t.Fatal(
			"package browser shards must keep evidence without copying binaries",
		)
	}
	agents := jobs["package-browser-agents"]
	if agents.allowsFailure() || !agents.needs("lint") ||
		agents.needs("coverage-test-binaries") || agents.Cache.Kind != 0 ||
		len(agents.Parallel.Matrix) != 0 ||
		!slices.Contains(
			agents.Script,
			"bash scripts/ci_browser_shard.sh browser-agents",
		) {
		t.Fatal(
			"a single job must run agent browser checks without the Go cache archive",
		)
	}
}

func TestLintCacheIsIsolatedFromTestAndProtectedCaches(t *testing.T) {
	lint := pipeline(t)["lint"]
	var cache struct {
		Key struct {
			Prefix string
			Files  []string
		}
		Paths  []string
		Policy string
		When   string
	}
	if err := lint.Cache.Decode(&cache); err != nil {
		t.Fatal(err)
	}
	for _, variable := range []string{
		"$CI_PROJECT_ID", "$CI_MERGE_REQUEST_SOURCE_PROJECT_ID",
		"$CI_MERGE_REQUEST_IID", "$CI_COMMIT_REF_PROTECTED",
		"$CI_COMMIT_REF_SLUG", "$GOTOOLCHAIN",
	} {
		if !strings.Contains(cache.Key.Prefix, variable) {
			t.Errorf("lint cache key does not isolate %s", variable)
		}
	}
	if !slices.Equal(cache.Paths, []string{".cache/golangci-lint/"}) ||
		cache.Policy != "pull-push" || cache.When != "on_success" ||
		lint.needs("coverage-test-binaries") {
		t.Fatal(
			"lint must own a separate cache without waiting for test builds",
		)
	}
	if !slices.Equal(cache.Key.Files, []string{
		"scripts/install_golangci_lint.sh", ".golangci.yml",
	}) {
		t.Fatal("lint cache must invalidate on tool and configuration changes")
	}
}

func TestConsumersDoNotUploadDownloadedArchives(t *testing.T) {
	data, err := os.ReadFile("../../.gitlab-ci.yml")
	if err != nil {
		t.Fatal(err)
	}
	var root struct {
		Default job `yaml:"default"`
	}
	if err := yaml.Unmarshal(data, &root); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{
		"artifacts/built-image-amd64/**/*", "artifacts/agent-build/**/*",
		"artifacts/native-test-bin/**/*", "artifacts/browser-bin/**/*",
		"artifacts/build.env", "artifacts/image.env",
	} {
		if !slices.Contains(root.Default.Artifacts.Exclude, path) {
			t.Errorf("consumers re-upload %s", path)
		}
	}
	if root.Default.Artifacts.ExpireIn != "1 day" {
		t.Fatal("diagnostics must expire after one day")
	}
}

func TestRootlessNamespacePreflightExit(t *testing.T) {
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "cat"),
		[]byte("#!/bin/sh\nprintf '0\\n'\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	for _, fixture := range []struct {
		runtime string
		exit    int
	}{{"podman", 77}, {"none", 1}} {
		t.Run(fixture.runtime, func(t *testing.T) {
			cmd := exec.Command("bash", "../../scripts/ci_rootless.sh")
			cmd.Env = append(
				os.Environ(),
				"GITLAB_CI=true",
				"CI_RUNTIME="+fixture.runtime,
				"PATH="+bin+":"+os.Getenv("PATH"),
			)
			output, err := cmd.CombinedOutput()
			if exit, ok := err.(*exec.ExitError); !ok ||
				exit.ExitCode() != fixture.exit {
				t.Fatalf("exit=%v want=%d: %s", err, fixture.exit, output)
			}
		})
	}
}
