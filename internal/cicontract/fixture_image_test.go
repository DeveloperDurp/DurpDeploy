package cicontract

import (
	"os"
	"os/exec"
	"path/filepath"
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

func TestDatabaseFixturePullWaitsForBothImages(t *testing.T) {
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
  */postgres:*) name=postgres; other=mssql ;;
  */mssql/server:*) name=mssql; other=postgres ;;
  *) exit 8 ;;
esac
touch "$STATE/$name-started"
for _ in $(seq 1 200); do
  [ ! -e "$STATE/$other-started" ] || break
  sleep .01
done
[ -e "$STATE/$other-started" ] || exit 8
if [ "$name" = postgres ]; then sleep .2; fi
touch "$STATE/$name-finished"
if [ "$FAULT" = "$name" ]; then exit 9; fi
`)
	for _, fault := range []string{"none", "postgres", "mssql"} {
		t.Run(fault, func(t *testing.T) {
			state := t.TempDir()
			cmd := exec.Command("bash", script, "database",
				filepath.Join(bin, "engine"), "--host=private")
			cmd.Env = append(os.Environ(), "STATE="+state, "FAULT="+fault,
				"GITLAB_CI=false", "TESTCONTAINERS_RYUK_DISABLED=true")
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
			if fault == "none" {
				if runErr != nil {
					t.Fatalf("database image setup: %v: %s", runErr, output)
				}
			} else if exit, ok := runErr.(*exec.ExitError); !ok ||
				exit.ExitCode() != 9 {
				t.Fatalf("want pull failure 9, got %v: %s", runErr, output)
			}
			for _, name := range []string{"postgres", "mssql"} {
				if _, err := os.Stat(
					filepath.Join(state, name+"-finished"),
				); err != nil {
					t.Fatalf("did not wait for %s: %v", name, err)
				}
			}
		})
	}
}
