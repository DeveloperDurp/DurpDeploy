#!/usr/bin/env bash
set -euo pipefail

usage() {
	printf '%s\n' \
		'usage: run_named_go_tests.sh [--race] [--tags TAGS] [--timeout DURATION] [--binary ABSOLUTE_PATH] --packages PACKAGES --tests EXPRESSION (--require NAMES | --require-file PATH)' >&2
}

packages_value=
tests_value=
require_value=
require_file=
binary=
race_flag=()
tags_flag=()
timeout_flag=()

while (($# > 0)); do
	case $1 in
	--race)
		race_flag=(-race)
		shift
		;;
	--tags | --timeout)
		if (($# < 2)); then usage; exit 2; fi
		if [[ $1 == --tags ]]; then
			tags_flag=(-tags "$2")
		else
			timeout_flag=(-timeout "$2")
		fi
		shift 2
		;;
	--packages | --tests | --require | --require-file | --binary)
		if (($# < 2)); then
			usage
			exit 2
		fi
		case $1 in
		--packages) packages_value=$2 ;;
		--tests) tests_value=$2 ;;
		--require) require_value=$2 ;;
		--require-file) require_file=$2 ;;
		--binary)
			if [[ $2 != /* || ! -f $2 || ! -x $2 ]]; then
				printf 'Expected an absolute path to an executable Go test binary: %s\n' "$2" >&2
				exit 2
			fi
			binary=$2
			;;
		esac
		shift 2
		;;
	*)
		usage
		exit 2
		;;
	esac
done

if [[ -z $packages_value || -z $tests_value ]]; then
	usage
	exit 2
fi
if [[ -n $require_value && -n $require_file ]] ||
	[[ -z $require_value && -z $require_file ]]; then
	usage
	exit 2
fi

read -r -a packages <<<"$packages_value"
if ((${#packages[@]} == 0)); then
	usage
	exit 2
fi
if [[ -n $binary ]] && ((${#packages[@]} != 1)); then
	printf 'A compiled Go test binary requires one package\n' >&2
	exit 2
fi

required=()
if [[ -n $require_value ]]; then
	IFS='|' read -r -a required <<<"$require_value"
else
	if [[ ! -f $require_file ]]; then
		printf 'require file does not exist: %s\n' "$require_file" >&2
		exit 2
	fi
	mapfile -t required <"$require_file"
fi
if ((${#required[@]} == 0)); then
	printf 'at least one required test event is required\n' >&2
	exit 2
fi
for name in "${required[@]}"; do
	if [[ -z $name ]]; then
		printf 'required test event names must not be empty\n' >&2
		exit 2
	fi
done

repo_root=$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)
events=$(mktemp "${TMPDIR:-/tmp}/durpdeploy-go-test-events.XXXXXX")
trap 'rm -f "$events"' EXIT

if [[ -n $binary ]]; then
	# The producer already compiled the imports. Resolve only the local
	# package directory and name, even when the module proxy is unavailable.
	package=$(GOPROXY=off GONOPROXY=none go list -find "${race_flag[@]}" "${tags_flag[@]}" \
		-f '{{.ImportPath}} {{.Dir}}' "${packages[0]}")
	if [[ -z $package || $package == *$'\n'* ]]; then
		printf 'A compiled Go test binary requires one package\n' >&2
		exit 2
	fi
	read -r package_name package_dir <<<"$package"
	# Keep the runner's status and leave cleanup stderr outside the pipeline.
	set +e
	(
		cd -- "$package_dir" || exit
		exec bash "$repo_root/scripts/go_test.sh" --binary "$binary" \
			-test.v=test2json -test.paniconexit0 -test.count=1 \
			-test.timeout="${timeout_flag[1]-10m}" -test.run="^(${tests_value})$"
	) | go tool test2json -t -p "$package_name" | tee "$events"
	statuses=("${PIPESTATUS[@]}")
else
	set +e
	bash "$repo_root/scripts/go_test.sh" -json -v -count=1 "${race_flag[@]}" \
		"${tags_flag[@]}" "${timeout_flag[@]}" \
		-run "^(${tests_value})$" "${packages[@]}" | tee "$events"
	statuses=("${PIPESTATUS[@]}")
fi
set -e

set +e
go run "$repo_root/scripts/run_named_go_tests_verify.go" \
	"${required[@]}" <"$events"
verify_status=$?
set -e

for status in "${statuses[@]}"; do
	if ((status != 0)); then
		exit "$status"
	fi
done
exit "$verify_status"
