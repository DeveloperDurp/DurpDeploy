#!/usr/bin/env bash
# Exercise the real stamped executable with no runtime configuration.
set -euo pipefail
directory=$(mktemp -d)
trap 'rm -rf "$directory"' EXIT
directory=$(cd -- "$directory" && pwd -P)
commit=$(git rev-parse HEAD)
number=$(git rev-list --count HEAD)
development_version="v0.0.0-dev.${number}+g${commit:0:12}"
release_version=v1.2.3+build.4
prebuilt=${1:-}
prebuilt_version=$development_version
trimpath=false
if [[ -n $prebuilt ]]; then
	prebuilt=$(realpath -- "$prebuilt")
	trimpath=true
	if [[ -n ${CI_COMMIT_TAG:-} ]]; then
		release_version=$CI_COMMIT_TAG
		prebuilt_version=$release_version
	fi
fi
for version in "$release_version" "$development_version"; do
	binary="$directory/durpdeploy"
	if [[ $version == "$prebuilt_version" && -n $prebuilt ]]; then
		binary=$prebuilt
	else
		CI_COMMIT_TAG='' BUILD_VERSION=$version BUILD_COMMIT=$commit \
			BUILD_NUMBER=$number BUILD_MODIFIED=false \
			bash scripts/build_server.sh -trimpath="$trimpath" -o "$binary"
	fi
	for argument in version --version -v; do
		output=$(cd "$directory" && env -i "$binary" "$argument")
		[[ "$output" == "durpdeploy $version (build $number, commit $commit)" ]]
		printf 'PASS: %s: %s\n' "$argument" "$output"
	done
	[[ ! -e "$directory/durpdeploy.db" ]]
done
go build -trimpath="$trimpath" -o "$directory/unstamped" ./cmd/server
[[ "$(env -i "$directory/unstamped" version)" == 'durpdeploy dev (build unknown, commit '* ]]
echo 'PASS: unstamped executable reports a development identity'
