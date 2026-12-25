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
	Retry         *struct {
		Max  int    `yaml:"max"`
		When string `yaml:"when"`
	} `yaml:"retry"`
	Environment struct {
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
	Variables    map[string]string `yaml:"variables"`
	BeforeScript []yaml.Node       `yaml:"before_script"`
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
	if current.Script == nil {
		current.Script = parent.Script
	}
	if current.Cache.Kind == 0 {
		current.Cache = parent.Cache
	}
	if current.Interruptible == nil {
		current.Interruptible = parent.Interruptible
	}
	if current.Retry == nil {
		current.Retry = parent.Retry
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
		"version", "images", "vet", "native-server", "security-scan",
		"sonarcloud", "agent-container-docker", "agent-container-podman-contracts",
	} {
		if jobs[name].Variables["GIT_DEPTH"] != "0" {
			t.Errorf("%s needs full Git history", name)
		}
	}
	if _, set := jobs["agent-container-podman"].Variables["GIT_DEPTH"]; set {
		t.Error("Podman staging and capacity must inherit the pipeline depth")
	}
}

func TestPublishersRequireSameCommitSecurityAndScannedImages(t *testing.T) {
	jobs := pipeline(t)
	for _, name := range []string{"publish-images", "publish-chart"} {
		current := jobs[name]
		for _, required := range []string{
			"version", "lint", "vet", "security-scan", "container-security",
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
				If:   `$CI_FULL_TESTS == "true"`,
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

func TestProtectedMainPushesSkipTestSuites(t *testing.T) {
	jobs := pipeline(t)
	if _, exists := jobs["main-test-gate"]; exists {
		t.Fatal("main-test-gate must not delay main publication")
	}
	if jobs["publish-images"].needs("main-test-gate") {
		t.Fatal("publish-images must not depend on main-test-gate")
	}
	env := []string{
		"CI_PIPELINE_SOURCE=push",
		"CI_COMMIT_BRANCH=main",
		"CI_DEFAULT_BRANCH=main",
		"CI_COMMIT_REF_PROTECTED=true",
		"CI_PROJECT_PATH=durfy/apps/durpdeploy",
		"DURPDEPLOY_AUTH_MFA_PARITY_REQUIRED=1",
	}
	for _, name := range []string{
		"e2e", "native-server", "argocd-stock", "dev-stacks", "fuzz",
		"race-tests", "pre-commit", "auth-mfa-parity", "transport-security",
		"resilience-calibration",
	} {
		if rulesEnabled(t, jobs[name].Rules, env) {
			t.Errorf("%s must not run on main pushes", name)
		}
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
	vet := jobs["vet"]
	const vetCommand = cacheScript + " make -j4 vet golines-check gofmt-check"
	if vet.Stage != "lint" || len(vet.Needs) != 0 || vet.allowsFailure() ||
		!slices.Equal(vet.Rules, jobs["lint"].Rules) ||
		!slices.Contains(vet.Script, vetCommand) {
		t.Fatal("vet and formatting must run alongside lint and block failures")
	}
	regular := []rule{
		{If: `$CI_PIPELINE_SOURCE == "merge_request_event"`},
		{If: `$CI_FULL_TESTS == "true" && ` +
			`($CI_PIPELINE_SOURCE == "web" || $CI_PIPELINE_SOURCE == "schedule")`},
	}
	for _, name := range []string{"e2e", "native-server", "argocd-stock"} {
		if !slices.Equal(jobs[name].Rules, regular) {
			t.Errorf("%s must run on merge requests or full tests", name)
		}
	}
	extended := []rule{
		{If: `$CI_PIPELINE_SOURCE == "merge_request_event" && ` +
			`$CI_MERGE_REQUEST_LABELS =~ /(^|,)full-ci(,|$)/`},
		{If: `$CI_FULL_TESTS == "true" && ` +
			`($CI_PIPELINE_SOURCE == "web" || $CI_PIPELINE_SOURCE == "schedule")`},
	}
	for _, name := range []string{
		"dev-stacks", "existing-server-e2e", "backup-restore", "database-tls",
		"agent-rollout", "agent-rollout-gate", "package-browser",
		"agent-rollout-handler", "package-browser-agents", "package-browser-argocd",
		"package-browser-resources", "browser-test-binary", "sqlite-test-template",
		"artifact-stress", "artifact-stress-large-bundle", "mobile-browser",
		"backup-restore-server", "backup-restore-native",
		"agent-test-binaries", "agent-browser-binaries",
		"auth-mfa-sqlite", "agent-smoke", "agent-image", "agent-container-docker",
		"agent-container-podman", "agent-container-podman-contracts",
		"agent-container-binary",
	} {
		if !slices.Equal(jobs[name].Rules, extended) {
			t.Errorf("%s must run only in an extended test pipeline", name)
		}
	}
	for _, name := range []string{
		"e2e", "coverage", "coverage-handlers", "coverage-server", "pre-commit",
	} {
		if jobs[name].allowsFailure() || !jobs[name].needs("lint") {
			t.Errorf("%s must be a blocking test after lint", name)
		}
	}
}

func TestPipelineFailurePolicies(t *testing.T) {
	jobs := pipeline(t)
	for _, name := range []string{
		"test-assets", "coverage-test-binaries", "coverage-handler-binaries",
		"ansible-test-image", "native-server", "sqlite-test-template",
		"browser-test-binary", "agent-test-binaries", "agent-container-binary",
		"agent-browser-binaries", "backup-restore-server", "agent-image",
	} {
		retry := jobs[name].Retry
		if retry == nil || retry.Max != 1 ||
			retry.When != "runner_system_failure" {
			t.Errorf("%s must retry only runner failures once", name)
		}
	}
	var podmanPolicy struct {
		ExitCodes int `yaml:"exit_codes"`
	}
	policy := jobs["agent-container-podman"].AllowFailure
	if policy.Kind != yaml.MappingNode || len(policy.Content) != 2 ||
		policy.Decode(&podmanPolicy) != nil || podmanPolicy.ExitCodes != 77 {
		t.Fatal("only the disabled user-namespace preflight may allow failure")
	}
	for _, name := range []string{
		"retain-image", "security-scan", "container-security", "api-token-telemetry",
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
	stackScript := strings.Join(jobs["dev-stacks"].Script, "\n")
	if !strings.Contains(
		stackScript,
		"make -j2 dev-stack-test e2e-parallel-test",
	) {
		t.Fatal("development stacks must run both isolation suites")
	}
	cmd := exec.Command("make", "-n", "dev-stack-test", "e2e-parallel-test")
	cmd.Dir = "../.."
	out, err := cmd.CombinedOutput()
	if err != nil ||
		!strings.Contains(string(out), "node scripts/dev_stack_test.mjs") ||
		!strings.Contains(string(out), "bash scripts/e2e_parallel_test.sh") {
		t.Fatalf("missing isolation checks: %v: %s", err, out)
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
				slices.Equal(current.Needs, []need{{Job: "helm-renderer"}}) &&
				rules[0] == (rule{If: `$CI_PIPELINE_SOURCE == "merge_request_event"`}) &&
				rules[1].If == "" && rules[1].When == "on_success" &&
				rules[1].AllowFailure == nil && rules[1].Needs != nil &&
				slices.Equal(*rules[1].Needs, []need{
					{Job: "version"}, {Job: "helm-renderer"},
				})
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
	const helmContext = "--build-context ci-helm=.cache/helm-renderer"
	if !strings.Contains(script, helmContext) {
		t.Fatal("the image build must use the shared Helm renderer")
	}
	scan := strings.Index(script, "container_scan.sh image")
	promote := strings.Index(script, `mv "$private/image.tar"`)
	if !strings.Contains(script, "--platform linux/amd64") ||
		strings.Contains(script, "arm64") || scan < 0 || promote <= scan {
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
	const db = "sqlite-test-template"
	jobs := pipeline(t)
	consumers := map[string][]string{
		"images":                 {"helm-renderer"},
		".built-app-test":        {"version", "images"},
		".native-app-test":       {nativeBinary},
		"e2e":                    {"version", "images"},
		"auth-mfa-sqlite":        {nativeBinary},
		"mobile-browser":         {"vet"},
		"dev-stacks":             {"version", "images"},
		"argocd-stock":           {nativeBinary},
		"existing-server-e2e":    {nativeBinary, browserBinary, db},
		"backup-restore":         {browserBinary, "backup-restore-server", db},
		"backup-restore-native":  {browserBinary, "backup-restore-server", db},
		"database-tls":           {browserBinary, db},
		"artifact-stress":        {browserBinary, db},
		"agent-container-docker": {"agent-image", "agent-container-binary", db},
		"agent-container-podman": {"agent-image", "agent-test-binaries"},
		"agent-container-podman-contracts": {
			"agent-image", "agent-test-binaries", "agent-container-binary", db,
		},
		"artifact-stress-large-bundle": {
			"vet", "test-assets",
		},
		"agent-rollout":         {browserBinary, db},
		"agent-rollout-handler": {browserBinary, db, "test-assets"},
		"agent-rollout-gate":    {"test-assets", db},
		"fuzz":                  {"test-assets"},
		"race-tests":            {"test-assets"},
		"agent-smoke":           {nativeBinary, "agent-image"},
		".agent-canary-runtime": {"agent-canary-server"},
		"agent-canary-main":     {"agent-canary-server"},
		"agent-canary-pinned":   {"agent-canary-server"},
		"retain-image":          {"images"},
		"publish-images":        {"version", "retain-image"},
		"publish-chart":         {"version"},
		"coverage-api": {
			"coverage-test-binaries",
			"ansible-test-image",
		},
		"coverage-api-no-ansible":   {"coverage-test-binaries"},
		"coverage-handlers":         {"coverage-handler-binaries"},
		".package-browser":          {browserBinary, db},
		"package-browser":           {browserBinary, db},
		"package-browser-argocd":    {browserBinary, db, "helm-renderer"},
		"package-browser-resources": {browserBinary, "ansible-test-image", db},
		"package-browser-agents":    {"agent-browser-binaries", db},
		"sonarcloud": {
			"coverage", "coverage-api", "coverage-handlers", "coverage-repository",
			"coverage-migrations", "coverage-server", "coverage-api-no-ansible",
		},
	}
	for _, name := range []string{
		"coverage-test-binaries", "coverage-repository",
		"coverage-handler-binaries", "coverage", "coverage-server",
		"coverage-migrations", "agent-test-binaries", "agent-container-binary",
		"agent-browser-binaries", "browser-test-binary", "backup-restore-server",
		"native-server", "pre-commit",
	} {
		consumers[name] = []string{"test-assets"}
	}
	for name, downloads := range consumers {
		for _, producer := range downloads {
			if !jobs[name].needs(producer) {
				t.Errorf("%s must download %s", name, producer)
			}
		}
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

func TestCoverageBuildPublishesOnlyTestBinariesAndCleanup(t *testing.T) {
	jobs := pipeline(t)
	assets := jobs["test-assets"]
	if assets.Stage != "prepare" || len(assets.Needs) != 0 ||
		assets.Artifacts.When != "on_success" ||
		assets.Artifacts.ExpireIn != "4 hours" ||
		!slices.Equal(assets.Artifacts.Paths, []string{
			"**/*_templ.go", "static/swagger-ui/", "bin/ci/go-test-cleanup",
		}) {
		t.Fatal("generate only the shared build inputs at pipeline startup")
	}
	for name, paths := range map[string][]string{
		"coverage-test-binaries": {
			"artifacts/coverage-bin/api.test",
			"artifacts/coverage-bin/go-test-cleanup",
		},
		"coverage-handler-binaries": {
			"artifacts/handler-coverage-bin/handler.test",
			"artifacts/handler-coverage-bin/agentserver.test",
			"artifacts/handler-coverage-bin/go-test-cleanup",
		},
	} {
		producer := jobs[name]
		if producer.Stage != "prepare" || len(producer.Needs) != 1 ||
			producer.allowsFailure() ||
			producer.Artifacts.When != "on_success" ||
			producer.Artifacts.ExpireIn != "4 hours" ||
			!slices.Equal(producer.Artifacts.Paths, paths) {
			t.Errorf("%s must publish only its test binaries and cleanup", name)
		}
	}
}

func TestHelmRendererPublishesOnlyVerifiedBuilds(t *testing.T) {
	renderer := pipeline(t)["helm-renderer"]
	const install = "bash scripts/install_helm_renderer.sh .cache/helm-renderer"
	if renderer.Stage != "prepare" || renderer.Needs == nil ||
		len(renderer.Needs) != 0 || renderer.allowsFailure() ||
		len(renderer.Script) == 0 || renderer.Script[0] != install ||
		renderer.Artifacts.When != "on_success" ||
		renderer.Artifacts.ExpireIn != "4 hours" ||
		!slices.Equal(renderer.Artifacts.Paths, []string{
			".cache/helm-renderer/helm", ".cache/helm-renderer/helm-LICENSE",
		}) {
		t.Fatal("publish the verified Helm binary and license together")
	}

	// A cache hit must still verify both files before using the renderer.
	dir := t.TempDir()
	for _, file := range []string{"helm", "helm-LICENSE"} {
		path := filepath.Join(dir, file)
		if err := os.WriteFile(path, []byte("invalid"), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	cmd := exec.Command("bash", "../../scripts/install_helm_renderer.sh", dir)
	cmd.Env = append(os.Environ(), "GOPROXY=off", "LC_ALL=C")
	out, err := cmd.CombinedOutput()
	if err == nil || !strings.Contains(string(out), "helm: FAILED") ||
		!strings.Contains(string(out), "helm-LICENSE: FAILED") {
		t.Fatalf("expected both checksum failures, got %v: %s", err, out)
	}
}

func TestGoBuildCacheIsolation(t *testing.T) {
	jobs := pipeline(t)
	readers := map[string]string{
		"images":                    "native-server",
		"agent-test-binaries":       "vet",
		"dev-stacks":                "vet",
		"security-scan":             "vet",
		"coverage-handler-binaries": "coverage-test-binaries",
		"coverage-server":           "coverage-test-binaries",
		"coverage-repository":       "coverage-test-binaries",
		"coverage-migrations":       "coverage-test-binaries",
		"coverage":                  "coverage-test-binaries",
		"agent-container-binary":    "browser-test-binary",
		"agent-browser-binaries":    "browser-test-binary",
		"backup-restore-server":     "browser-test-binary",
		"agent-rollout-gate":        "browser-test-binary",
		"agent-rollout-handler":     "browser-test-binary",
		"race-tests":                "browser-test-binary",
	}
	for name, source := range readers {
		checkReadOnlyBuildCache(t, jobs[name], name, source)
	}
	writers := map[string]string{
		"coverage-test-binaries": "coverage-build-v2-",
		"browser-test-binary":    "race-build-v2-",
		"transport-security":     "transport-build-v2-",
		"vet":                    "vet-build-v2-",
	}
	for name, prefix := range writers {
		checkIsolatedCache(t, jobs[name], prefix,
			".cache/go-test-build.tar", "go.mod", "go.sum")
		script := strings.Join(jobs[name].Script, "\n")
		if name != "transport-security" && name != "vet" &&
			!strings.Contains(script, cacheScript+" go test -c ") {
			t.Errorf("%s must cache only the compile step", name)
		}
	}
	for name, current := range jobs {
		switch name {
		case "helm-renderer":
			checkIsolatedCache(t, current, "helm-renderer-",
				".cache/helm-renderer/", "scripts/install_helm_renderer.sh")
		case "argocd-stock":
			checkIsolatedCache(t, current, "argocd-stock-tools-",
				".cache/argocd-stock/", "scripts/argocd_stock_e2e.sh")
		case "native-server":
			checkNativeServerCache(t, current)
		case "fuzz", "lint", "sonarcloud":
			continue
		default:
			if readers[name] == "" && writers[name] == "" &&
				current.Cache.Kind == yaml.MappingNode {
				t.Errorf("%s must use the CI image's Go dependency cache", name)
			}
		}
	}
}

func TestTransportCachesOnlyPrivateBuild(t *testing.T) {
	data, err := os.ReadFile("../../scripts/https_security_test.sh")
	if err != nil {
		t.Fatal(err)
	}
	const build = `"${build_cache[@]}" bash scripts/transport_build.sh`
	if !strings.Contains(string(data), cacheScript) ||
		!strings.Contains(string(data), build) {
		t.Fatal("cache only the private transport build")
	}
}

func TestBundleStressRunsTheVettedBuild(t *testing.T) {
	jobs := pipeline(t)
	bundle := jobs["artifact-stress-large-bundle"]
	build := strings.Join(jobs["vet"].Script, "\n")
	run := strings.Join(bundle.Script, "\n")
	const binary = "artifacts/browser-bin/bundle.test"
	const required = "required=TestArtifactLargeTerraformBundleE2E"
	if !strings.Contains(build, "-tags=e2e,artifactstress -o "+binary) ||
		!bundle.needs("lint") || bundle.allowsFailure() ||
		!strings.Contains(run, binary) ||
		!strings.Contains(run, required) ||
		!strings.Contains(run, `--binary "$binary"`) ||
		!strings.Contains(run, `--require "$required"`) {
		t.Fatal("require the large bundle case from the shared vet build")
	}
}

func TestRaceTestsJobIsLowImpactAndBlocking(t *testing.T) {
	data, err := os.ReadFile("../../.gitlab/ci/test.yml")
	if err != nil {
		t.Fatal(err)
	}
	var config struct {
		RaceTests struct {
			Timeout string `yaml:"timeout"`
		} `yaml:"race-tests"`
	}
	if err := yaml.Unmarshal(data, &config); err != nil {
		t.Fatal(err)
	}
	jobs := pipeline(t)
	race := jobs["race-tests"]
	if race.Stage != "validate" || config.RaceTests.Timeout != "15 minutes" ||
		race.allowsFailure() ||
		race.Environment.Name != "" || race.When != "" ||
		race.Variables["CI_RUNTIME"] != "none" ||
		race.Variables["KUBERNETES_CPU_REQUEST"] != "1" ||
		race.Variables["KUBERNETES_CPU_LIMIT"] != "2" ||
		race.Variables["KUBERNETES_MEMORY_REQUEST"] != "1Gi" ||
		race.Variables["KUBERNETES_MEMORY_LIMIT"] != "3Gi" ||
		race.Variables["GOMEMLIMIT"] != "1GiB" {
		t.Fatal("race-tests must stay low-impact, isolated, and blocking")
	}
	hasOptionalAssets := slices.ContainsFunc(race.Needs, func(n need) bool {
		return n.Job == "test-assets" && n.Optional
	})
	if !race.needs("lint") || !hasOptionalAssets {
		t.Fatal("race-tests must follow lint and allow standalone schedules")
	}
	wantRules := []rule{
		{If: `$CI_PIPELINE_SOURCE == "merge_request_event"`},
		{If: `$CI_PIPELINE_SOURCE == "schedule"`},
		{If: `$CI_FULL_TESTS == "true" && $CI_PIPELINE_SOURCE == "web"`},
	}
	if !slices.Equal(race.Rules, wantRules) {
		t.Fatalf("unexpected race-tests rules: %+v", race.Rules)
	}
	script := strings.Join(race.Script, "\n")
	for _, token := range []string{
		"-race -count=1",
		"-skip '^.*/(PostgreSQL|SQLServer|postgres|mssql)$'",
		"grep -vE 'SQLServer|Postgres|MSSQL'",
	} {
		if !strings.Contains(script, token) {
			t.Fatalf("race-tests script missing %q", token)
		}
	}
}

func TestRaceSuitesShareOneMigratedSQLiteTemplate(t *testing.T) {
	jobs := pipeline(t)
	template := jobs["sqlite-test-template"]
	const prepare = "go run -race scripts/ci_sqlite_template.go"
	if template.Stage != "prepare" || template.Needs == nil ||
		len(template.Needs) != 0 || template.allowsFailure() ||
		template.Variables["CI_RUNTIME"] != "none" ||
		!slices.Contains(template.Script, prepare) ||
		template.Artifacts.When != "on_success" ||
		template.Artifacts.ExpireIn != "4 hours" ||
		!slices.Equal(template.Artifacts.Paths,
			[]string{"artifacts/browser-bin/api.test.db"}) {
		t.Fatal("prepare the race-enabled template alongside the test builds")
	}
	for _, name := range []string{
		"agent-rollout-gate", "agent-rollout", "agent-container-docker",
		"agent-container-podman-contracts", "package-browser-agents",
	} {
		if jobs[name].Variables["CI_USE_SQLITE_TEMPLATE"] != "true" {
			t.Errorf("%s must use the shared SQLite fixture", name)
		}
	}
}

func TestPackageBrowserShardsDownloadBinariesAndKeepEvidence(t *testing.T) {
	jobs := pipeline(t)
	mobile := jobs["mobile-browser"]
	vet := jobs["vet"]
	if !mobile.needs("lint") || !mobile.needs("vet") ||
		mobile.allowsFailure() || vet.Artifacts.When != "on_success" ||
		!slices.Equal(vet.Artifacts.Paths, []string{"artifacts/browser-bin/"}) {
		t.Fatal("mobile checks must use the binary from a successful vet job")
	}
	producer := jobs["browser-test-binary"]
	if producer.Stage != "prepare" || len(producer.Needs) != 1 ||
		producer.allowsFailure() ||
		producer.Artifacts.When != "on_success" ||
		producer.Artifacts.ExpireIn != "4 hours" ||
		!slices.Equal(
			producer.Artifacts.Paths,
			[]string{
				"artifacts/browser-bin/api.test",
				"artifacts/browser-bin/go-test-cleanup",
			},
		) {
		t.Fatal("browser preparation must publish the binary and cleanup")
	}
	for _, name := range []string{
		"package-browser", "package-browser-resources", "package-browser-argocd",
	} {
		browser := jobs[name]
		if browser.allowsFailure() || !browser.needs("lint") ||
			!browser.needs("browser-test-binary") ||
			browser.Cache.Kind != yaml.SequenceNode ||
			len(browser.Cache.Content) != 0 {
			t.Errorf("%s must load the binary and skip cache restore", name)
		}
		if len(browser.Script) == 0 ||
			!strings.Contains(browser.Script[0], "ci-browser-images") {
			t.Errorf("%s must prepare its fixture images before tests", name)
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
}

func TestAgentBrowserUsesStampedBinaries(t *testing.T) {
	jobs := pipeline(t)
	build := jobs["agent-browser-binaries"]
	if build.Stage != "prepare" ||
		build.allowsFailure() || !slices.Contains(build.Script,
		"bash scripts/ci_test_shard.sh build-browser-agents") {
		t.Fatal("prepare both stamped agent browser binaries")
	}
	agents := jobs["package-browser-agents"]
	if agents.allowsFailure() || !agents.needs("lint") ||
		!agents.needs("agent-browser-binaries") ||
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

func TestFourWorkerJobsKeepTheirCPULimit(t *testing.T) {
	jobs := pipeline(t)
	for _, name := range []string{
		"lint", "coverage-test-binaries", "coverage-handler-binaries",
		"test-assets", "helm-renderer",
	} {
		vars := jobs[name].Variables
		if vars["GOMAXPROCS"] != "4" || vars["KUBERNETES_CPU_LIMIT"] != "4" ||
			vars["GOFLAGS"] != "-mod=readonly -p=4" {
			t.Errorf("%s needs four CPUs and four Go build workers", name)
		}
	}
}

func TestFullPipelineStaggersBuildsWithoutArtifactTransfers(t *testing.T) {
	jobs := pipeline(t)
	for name, predecessor := range map[string]string{
		"fuzz":                   "version",
		"agent-browser-binaries": "ansible-test-image",
		"agent-image":            "ansible-test-image",
		"agent-test-binaries":    "lint",
		"agent-container-binary": "lint",
		"backup-restore-server":  "lint",
	} {
		needs := slices.DeleteFunc(slices.Clone(jobs[name].Needs),
			func(n need) bool { return n.Job == "test-assets" })
		if len(needs) != 1 || needs[0].Job != predecessor ||
			needs[0].Artifacts == nil || *needs[0].Artifacts ||
			len(jobs[predecessor].Needs) != 0 {
			t.Errorf("%s must follow %s without artifacts", name, predecessor)
		}
	}
}

func TestLintCacheIsIsolatedFromTestAndProtectedCaches(t *testing.T) {
	lint := pipeline(t)["lint"]
	caches := lint.Cache.Content
	if lint.Cache.Kind != yaml.SequenceNode || len(caches) != 2 {
		t.Fatal("keep lint analysis separate from read-only Go objects")
	}
	lint.Cache = *caches[0]
	checkIsolatedCache(t, lint, "lint-", ".cache/golangci-lint.tar",
		"scripts/install_golangci_lint.sh", ".golangci.yml")
	lint.Cache = *caches[1]
	checkReadOnlyBuildCache(t, lint, "lint", "vet")
	if len(lint.Needs) != 0 {
		t.Fatal("lint must start without waiting for builds or vet")
	}
}

func TestLintCacheOnColdAndWarmRuns(t *testing.T) {
	script := strings.Join(pipeline(t)["lint"].Script, "\n")
	cmd := exec.Command("bash", "-euc", `
make() {
  [[ $* == '-j3 lint' ]]
  mkdir -p "$GOLANGCI_LINT_CACHE/00"
  if [[ $run == warm ]]; then
    grep -qx cold "$GOLANGCI_LINT_CACHE/00/result"
  fi
  echo "$run" > "$GOLANGCI_LINT_CACHE/00/result"
}
hadolint() { [[ $* == '--failure-threshold warning Dockerfile' ]]; }
export CI_PROJECT_DIR=$PWD
export GOLANGCI_LINT_CACHE=$PWD/.cache/golangci-lint
for run in cold warm; do
  `+script+`
  grep -qx "$run" "$GOLANGCI_LINT_CACHE/00/result"
  tar -xOf "$GOLANGCI_LINT_CACHE.tar" ./00/result | grep -qx cold
  rm -r "$GOLANGCI_LINT_CACHE"
done
`)
	cmd.Dir = t.TempDir()
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("lint cache: %v: %s", err, out)
	}
}

const cacheScript = "bash scripts/ci_go_build_cache.sh"

func checkReadOnlyBuildCache(t *testing.T, reader job, name, source string) {
	t.Helper()
	if name != "images" {
		before := reader.BeforeScript
		if len(before) != 2 || before[0].Tag != "!reference" ||
			before[1].Value != cacheScript {
			t.Errorf("%s must restore objects after the default setup", name)
		}
	}
	var cache map[string]yaml.Node
	if err := reader.Cache.Decode(&cache); err != nil {
		t.Fatal(err)
	}
	if len(cache) != 3 || cache["policy"].Value != "pull" {
		t.Fatalf("only %s can write its build cache", source)
	}
	for _, field := range []string{"key", "paths"} {
		node := cache[field]
		var path []string
		if node.Tag != "!reference" || node.Decode(&path) != nil ||
			!slices.Equal(path, []string{source, "cache", field}) {
			t.Fatalf("reuse %s cache %s", source, field)
		}
	}
}

func checkNativeServerCache(t *testing.T, native job) {
	t.Helper()
	const dir = ".cache/go-native-build"
	checkIsolatedCache(t, native, "native-build-v2-",
		dir+".tar", "go.mod", "go.sum")
	if native.Variables["GOCACHE"] != "$CI_PROJECT_DIR/"+dir {
		t.Fatal("native-server must compile with its own cache")
	}
	script := strings.Join(native.Script, "\n")
	if !strings.Contains(script, "scripts/build_server.sh -trimpath") ||
		!strings.Contains(script, "scripts/build_version_test.sh") {
		t.Fatal("rebuild and verify the stamped server on every run")
	}
}

func checkIsolatedCache(
	t *testing.T, j job, prefix, path string, files ...string,
) {
	t.Helper()
	var cache struct {
		Key struct {
			Prefix string
			Files  []string
		}
		Paths  []string
		Policy string
		When   string
	}
	if err := j.Cache.Decode(&cache); err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(cache.Key.Prefix, prefix) {
		t.Fatalf("cache for %s must have its own key prefix", path)
	}
	for _, variable := range []string{
		"$CI_PROJECT_ID", "$CI_MERGE_REQUEST_SOURCE_PROJECT_ID",
		"$CI_MERGE_REQUEST_IID", "$CI_COMMIT_REF_PROTECTED",
		"$CI_COMMIT_REF_SLUG", "$GOTOOLCHAIN",
	} {
		if !strings.Contains(cache.Key.Prefix, variable) {
			t.Errorf("cache key for %s does not isolate %s", path, variable)
		}
	}
	if !slices.Equal(cache.Paths, []string{path}) ||
		cache.Policy != "pull-push" || cache.When != "on_success" {
		t.Fatalf("cache only %s after success", path)
	}
	if !slices.Equal(cache.Key.Files, files) {
		t.Fatalf("cache for %s must invalidate on changes to %v", path, files)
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
