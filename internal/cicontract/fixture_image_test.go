package cicontract

import (
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
)

func TestFixtureImagePullsOnlyWhenMissing(t *testing.T) {
	script, err := filepath.Abs("../../scripts/ensure_fixture_image.sh")
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, ci, fault   string
		runs, pulls, exit int
	}{
		{"cache hit", "true", "none", 2, 1, 0},
		{"transient retry", "true", "first", 1, 2, 0},
		{"exhausted retries", "true", "always", 1, 3, 9},
		{"local failure", "false", "always", 1, 1, 9},
	} {
		t.Run(tc.name, func(t *testing.T) {
			directory := t.TempDir()
			sleep := fixtureCommand(t, "sleep", `exit 0`)
			timeout := fixtureCommand(t, "timeout", `
set -eu
[ "$1" = --kill-after=5s ]
[ "$2" = 120s ]
shift 2
exec "$@"
`)
			bin := fixtureCommand(t, "engine", `
set -eu
[ "$1" = --host=private ]
shift
printf '%s\n' "$*" >> "$STATE/calls"
case $1 in
  image) [ -e "$STATE/image" ] ;;
  pull)
    if [ "$FAULT" = always ]; then exit 9; fi
    if [ "$FAULT" = first ] && [ ! -e "$STATE/retry" ]; then
      touch "$STATE/retry"
      exit 124
    fi
    touch "$STATE/image" ;;
  *) exit 1 ;;
esac
`)
			for range tc.runs {
				command := exec.Command("bash", script, "fixture:tag",
					filepath.Join(bin, "engine"), "--host=private")
				command.Env = append(os.Environ(), "STATE="+directory,
					"FAULT="+tc.fault, "GITLAB_CI="+tc.ci,
					"PATH="+sleep+":"+timeout+":"+os.Getenv("PATH"))
				output, err := command.CombinedOutput()
				exit := 0
				if err != nil {
					if failure, ok := err.(*exec.ExitError); ok {
						exit = failure.ExitCode()
					} else {
						t.Fatal(err)
					}
				}
				if exit != tc.exit {
					t.Fatalf("pull exit=%d want=%d: %s", exit, tc.exit, output)
				}
			}
			calls, err := os.ReadFile(filepath.Join(directory, "calls"))
			if err != nil {
				t.Fatal(err)
			}
			if got := strings.Count(
				string(calls),
				"pull fixture:tag",
			); got != tc.pulls {
				t.Fatalf("pull count=%d want=%d: %s", got, tc.pulls, calls)
			}
		})
	}
}

func TestBrowserFixtureImages(t *testing.T) {
	bin := fixtureCommand(t, "engine", `
[ "$1" = pull ] || exit 1
echo "${2%@*}" >&2
`)
	const bash = "harbor.durp.info/dockerhub/library/bash:5.2"
	const staging = "mirror/library/alpine"
	for shard, want := range map[string][]string{
		"permissions": {bash, staging},
		"settings":    {bash, staging},
		"execution":   {bash, staging, "mirror/library/bash"},
		"resources":   {bash, staging},
		"navigation":  {bash, "mirror/library/caddy:2-alpine"},
		"argocd":      {},
	} {
		cmd := exec.Command("make", "-j2", "-s", "--no-print-directory",
			"ci-browser-images")
		cmd.Dir = "../.."
		cmd.Env = []string{
			"PATH=" + os.Getenv("PATH"), "GITLAB_CI=true",
			"BROWSER_SHARD=" + shard, "DURPDEPLOY_DOCKERHUB_MIRROR=mirror",
			"DURPDEPLOY_CONTAINER_RUNTIME=" + filepath.Join(bin, "engine"),
		}
		out, err := cmd.CombinedOutput()
		got := strings.Fields(string(out))
		slices.Sort(got)
		if err != nil || !slices.Equal(got, want) {
			t.Errorf("%s: got %q (%v), want %q", shard, out, err, want)
		}
	}
}

func TestCoverageWorkloadsRequireAllImages(t *testing.T) {
	checkWorkloadImages(t, "make -j2 ci-coverage-workloads")
}

func TestExecutionBrowserRequiresAllImages(t *testing.T) {
	checkWorkloadImages(t, "make -j2 ci-browser-images BROWSER_SHARD=execution")
}

func TestRolloutVerificationRequiresAllImages(t *testing.T) {
	checkWorkloadImages(t, pipeline(t)["agent-rollout"].Script[0])
}

func checkWorkloadImages(t *testing.T, setup string) {
	t.Helper()
	bin := fixtureCommand(t, "docker", `
[ "$1" = pull ] || exit 1
echo "${2%@*}" >&2
[ "${2%@*}" != "$FAULT" ]
`)
	want := []string{
		"harbor.durp.info/dockerhub/library/bash:5.2",
		"mirror/library/alpine",
		"mirror/library/bash",
	}
	for _, fault := range append([]string{""}, want...) {
		cmd := exec.Command("bash", "-ec", setup)
		cmd.Dir = "../.."
		cmd.Env = []string{
			"PATH=" + bin + ":" + os.Getenv("PATH"), "FAULT=" + fault,
			"DURPDEPLOY_DOCKERHUB_MIRROR=mirror",
			"ROLLOUT_SHARD=verification", "MAKEFLAGS=-s --no-print-directory",
		}
		out, err := cmd.CombinedOutput()
		if (err == nil) != (fault == "") {
			t.Fatalf("fault=%q: %v: %s", fault, err, out)
		}
		if fault == "" {
			got := strings.Fields(string(out))
			slices.Sort(got)
			if !slices.Equal(got, want) {
				t.Fatalf("got %q, want %q", got, want)
			}
		}
	}
}

func TestCoverageBuildRequiresImagesAndCompiler(t *testing.T) {
	jobs := pipeline(t)
	const commands = `
install() { return 0; }
make() {
  [[ $1 == ci-coverage-database ]] || return 41
  echo images
  return "$PULL_STATUS"
}
go() {
  [[ $1 == test && $2 == -c ]] || return 42
  echo compile
  return "$BUILD_STATUS"
}
`
	for _, name := range []string{
		"coverage-repository", "coverage-server", "coverage-migrations",
	} {
		script := jobs[name].Script
		if len(script) < 2 {
			t.Fatalf("%s has no build step", name)
		}
		for _, tc := range []struct {
			pull, build string
			want        int
		}{{"0", "0", 0}, {"7", "0", 7}, {"0", "8", 8}} {
			cmd := exec.Command("bash", "-ec",
				commands+strings.Join(script[:2], "\n"))
			cmd.Dir = t.TempDir()
			cmd.Env = []string{
				"PULL_STATUS=" + tc.pull,
				"BUILD_STATUS=" + tc.build,
			}
			out, err := cmd.CombinedOutput()
			if cmd.ProcessState == nil ||
				cmd.ProcessState.ExitCode() != tc.want ||
				!strings.Contains(string(out), "images") ||
				!strings.Contains(string(out), "compile") {
				t.Fatalf("%s: want %d, got %v: %s", name, tc.want, err, out)
			}
		}
	}
}

func TestDatabaseFixturePullWaitsForAllImages(t *testing.T) {
	script, err := filepath.Abs("../../scripts/ci_fixture_images.sh")
	if err != nil {
		t.Fatal(err)
	}
	bin := fixtureCommand(t, "engine", `
set -eu
[ "$1" = --host=private ]
shift
[ "$1" = pull ] || exit 1
case "$2" in
  */ryuk:*) name=ryuk; other=mssql ;;
  */postgres:*)
    name=postgres; other=mssql
    [ "$TESTCONTAINERS_RYUK_DISABLED" = true ] || [ -e "$STATE/ryuk-finished" ] ;;
  */mssql/server:*)
    name=mssql; other=postgres
    if [ "$FAULT" = ryuk ]; then other=ryuk; fi ;;
  *) exit 8 ;;
esac
touch "$STATE/$name-started"
# The first pull can start before Go resolves the pinned Ryuk version.
for _ in $(seq 1 1000); do
  [ ! -e "$STATE/$other-started" ] || break
  sleep .01
done
[ -e "$STATE/$other-started" ] || exit 8
if [ "$name" = mssql ]; then sleep .2; fi
touch "$STATE/$name-finished"
if [ "$FAULT" = "$name" ]; then exit 9; fi
`)
	for _, tc := range []struct {
		fault, skipped string
		exit           int
	}{
		{"none", "", 0},
		{"ryuk", "postgres", 9},
		{"postgres", "", 9},
		{"mssql", "", 9},
		{"disabled", "ryuk", 0},
	} {
		t.Run(tc.fault, func(t *testing.T) {
			state := t.TempDir()
			cmd := exec.Command("bash", script, "database",
				filepath.Join(bin, "engine"), "--host=private")
			disabled := tc.fault == "disabled"
			cmd.Env = append(
				os.Environ(),
				"STATE="+state,
				"FAULT="+tc.fault,
				"GITLAB_CI=false",
				"TESTCONTAINERS_RYUK_DISABLED="+strconv.FormatBool(disabled),
			)
			// A subprocess can keep a pipe open after its parent exits.
			log, err := os.Create(filepath.Join(state, "pull.log"))
			if err != nil {
				t.Fatal(err)
			}
			cmd.Stdout, cmd.Stderr = log, log
			runErr := cmd.Run()
			if err := log.Close(); err != nil {
				t.Fatal(err)
			}
			output, err := os.ReadFile(log.Name())
			if err != nil {
				t.Fatal(err)
			}
			if (runErr == nil) != (tc.exit == 0) || cmd.ProcessState == nil ||
				cmd.ProcessState.ExitCode() != tc.exit {
				t.Fatalf("want exit %d, got %v: %s", tc.exit, runErr, output)
			}
			checkDatabasePulls(t, state, tc.skipped)
		})
	}
}

func checkDatabasePulls(t *testing.T, state, skipped string) {
	t.Helper()
	for _, name := range []string{"ryuk", "postgres", "mssql"} {
		if name == skipped {
			_, err := os.Stat(filepath.Join(state, name+"-started"))
			if !os.IsNotExist(err) {
				t.Fatalf("unexpected pull for %s: %v", name, err)
			}
			continue
		}
		if _, err := os.Stat(filepath.Join(state, name+"-finished")); err != nil {
			t.Fatalf("did not wait for %s: %v", name, err)
		}
	}
}
