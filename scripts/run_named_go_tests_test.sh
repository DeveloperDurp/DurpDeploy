#!/usr/bin/env bash
set -euo pipefail

repo_root=$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)
fixture=$(mktemp -d "$repo_root/.named-go-tests.XXXXXX")
trap 'rm -rf "$fixture"' EXIT
mkdir -p "$fixture/one" "$fixture/two"

cat >"$fixture/one/named_test.go" <<'EOF'
package one

import (
	"os"
	"syscall"
	"testing"
	"time"
)

func TestPass(t *testing.T) {}

func TestParent(t *testing.T) {
	t.Run("Leaf", func(t *testing.T) {})
}

func TestSkipped(t *testing.T) {
	t.Skip("fixture")
}

func TestPackageDirectory(t *testing.T) {
	if _, err := os.Stat("named_test.go"); err != nil {
		t.Fatal(err)
	}
}

func TestFailure(t *testing.T) {
	t.Fatal("fixture failure")
}

func TestTimeout(t *testing.T) {
	time.Sleep(time.Second)
}

func TestInterrupted(t *testing.T) {
	if err := syscall.Kill(os.Getppid(), syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	time.Sleep(time.Second)
}
EOF

cat >"$fixture/one/tagged_test.go" <<'EOF'
//go:build namedfixture

package one

import "testing"

func TestTagged(t *testing.T) {}
EOF

cat >"$fixture/two/named_test.go" <<'EOF'
package two

import "testing"

func TestPass(t *testing.T) {}
EOF

runner="$repo_root/scripts/run_named_go_tests.sh"
readonly passing_test=TestPass
package_one="./${fixture#"$repo_root/"}/one"
package_two="./${fixture#"$repo_root/"}/two"

expect_pass() {
	if ! "$runner" "$@" >/dev/null 2>&1; then
		printf 'expected pass: %q ' "$@" >&2
		printf '\n' >&2
		exit 1
	fi
}

expect_fail() {
	if "$runner" "$@" >/dev/null 2>&1; then
		printf 'expected failure: %q ' "$@" >&2
		printf '\n' >&2
		exit 1
	fi
}

expect_pass \
	--packages "$package_one" \
	--tests "${passing_test}|TestParent" \
	--require "${passing_test}|TestParent/Leaf"
expect_pass --tags namedfixture --timeout 30s \
	--packages "$package_one" --tests TestTagged --require TestTagged
expect_fail --timeout invalid \
	--packages "$package_one" --tests "$passing_test" --require "$passing_test"
expect_fail \
	--packages "$package_one" --tests TestTagged --require TestTagged
expect_fail \
	--packages "$package_one" \
	--tests "$passing_test" \
	--require 'TestMissing'
expect_fail \
	--packages "$package_one" \
	--tests 'TestParent' \
	--require 'TestParent/MissingLeaf'
expect_fail \
	--packages "$package_one" \
	--tests 'TestSkipped' \
	--require 'TestSkipped'
expect_fail \
	--packages "$package_one $package_two" \
	--tests "$passing_test" \
	--require "$passing_test"

require_file="$fixture/required.txt"
: >"$require_file"
expect_fail \
	--packages "$package_one" \
	--tests "$passing_test" \
	--require-file "$require_file"
printf '%s\n' "$passing_test" >"$require_file"
expect_pass \
	--packages "$package_one" \
	--tests "$passing_test" \
	--require-file "$require_file"
expect_fail \
	--packages "$package_one" \
	--tests "$passing_test" \
	--require "$passing_test" \
	--require-file "$require_file"

binary="$fixture/one.test"
go test -c -tags=namedfixture -race -o "$binary" "$package_one"
rm "$fixture/one/tagged_test.go"
compiled=(--binary "$binary" --tags namedfixture --race --packages "$package_one")
expect_pass "${compiled[@]}" --timeout 30s \
	--tests 'TestTagged|TestPackageDirectory|TestParent' \
	--require 'TestTagged|TestPackageDirectory|TestParent/Leaf'
expect_fail "${compiled[@]}" --tests TestSkipped --require TestSkipped
expect_fail "${compiled[@]}" --tests TestMissing --require TestMissing
expect_fail "${compiled[@]}" --tests 'TestPass|TestFailure' --require TestPass
expect_fail "${compiled[@]}" --timeout invalid --tests TestPass --require TestPass
expect_fail --binary "$fixture/missing.test" \
	--packages "$package_one" --tests TestPass --require TestPass
expect_fail --binary "$binary" \
	--packages "$package_one $package_two" --tests TestPass --require TestPass

if output=$("$runner" "${compiled[@]}" --timeout 100ms \
	--tests 'TestPass|TestTimeout' --require TestPass 2>&1) ||
	[[ $output != *'test timed out after 100ms'* ]]; then
	printf 'expected the compiled test to time out\n%s\n' "$output" >&2
	exit 1
fi

status=0
output=$("$runner" "${compiled[@]}" \
	--tests 'TestPass|TestInterrupted' --require TestPass 2>&1) || status=$?
if ((status != 143)); then
	printf 'expected the interrupted runner to exit 143, got %d\n%s\n' "$status" "$output" >&2
	exit 1
fi

printf 'run_named_go_tests adversarial contract: PASS\n'
