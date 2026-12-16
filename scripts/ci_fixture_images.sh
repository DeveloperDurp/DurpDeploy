#!/usr/bin/env bash
# Pull selected CI fixtures before starting test processes and deadlines.
set -euo pipefail
suite=${1:?usage: ci_fixture_images.sh staging|verification|reaper|database|caddy ENGINE [ENGINE_OPTIONS...]}
shift
root=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")/.." && pwd)
cd "$root"

case $suite in
  caddy)
    dockerhub_prefix=${DURPDEPLOY_DOCKERHUB_MIRROR:-docker.io}
    caddy_image=${DURPDEPLOY_E2E_CADDY_IMAGE:-${dockerhub_prefix%/}/library/caddy:2-alpine}
    bash scripts/ensure_fixture_image.sh "$caddy_image" "$@"
    ;;
  staging)
    image=$(sed -n 's/^const artifactHelperImage = "\([^"]*\)"$/\1/p' internal/runner/artifact_staging.go)
    if [[ ! $image =~ ^docker\.io/[^[:space:]]+@sha256:[a-f0-9]{64}$ ]]; then
      echo 'Could not resolve the pinned staging helper image.' >&2
      exit 1
    fi
    if [[ -n ${DURPDEPLOY_DOCKERHUB_MIRROR:-} ]]; then
      image="${DURPDEPLOY_DOCKERHUB_MIRROR%/}/${image#docker.io/}"
    fi
    bash scripts/ensure_fixture_image.sh "$image" "$@"
    ;;
  verification)
    image=$(sed -n 's/^[[:space:]]*BashImage = "\([^"]*\)"$/\1/p' internal/verification/settings.go)
    if [[ ! $image =~ ^docker\.io/[^[:space:]]+@sha256:[a-f0-9]{64}$ ]]; then
      echo 'Could not resolve the pinned Bash verification image.' >&2
      exit 1
    fi
    if [[ -n ${DURPDEPLOY_DOCKERHUB_MIRROR:-} ]]; then
      image="${DURPDEPLOY_DOCKERHUB_MIRROR%/}/${image#docker.io/}"
    fi
    bash scripts/ensure_fixture_image.sh "$image" "$@"
    ;;
  reaper)
    if [[ ${TESTCONTAINERS_RYUK_DISABLED:-false} != true ]]; then
      source=$(go mod download -json github.com/testcontainers/testcontainers-go | jq -er '.Dir')
      ryuk=$(sed -n 's/^const ReaperDefaultImage = "\([^"]*\)"$/\1/p' "$source/internal/config/config.go")
      if [[ ! $ryuk =~ ^testcontainers/ryuk:[A-Za-z0-9._-]+$ ]]; then
        echo 'Could not resolve the locked Testcontainers Ryuk image.' >&2
        exit 1
      fi
      prefix=${TESTCONTAINERS_HUB_IMAGE_NAME_PREFIX:-harbor.durp.info/dockerhub}
      bash scripts/ensure_fixture_image.sh "${prefix%/}/$ryuk" "$@"
    fi
    ;;
  database)
    # Start the largest pull first. Ryuk and PostgreSQL share the other slot.
    bash scripts/ensure_fixture_image.sh harbor.durp.info/microsoft/mssql/server:2022-latest "$@" &
    mssql_pull=$!
    status=0
    bash scripts/ci_fixture_images.sh reaper "$@" || status=$?
    if ((status == 0)); then
      bash scripts/ensure_fixture_image.sh harbor.durp.info/dockerhub/library/postgres:16-alpine "$@" || status=$?
    fi
    wait "$mssql_pull" || status=$?
    exit "$status"
    ;;
  *) printf 'Unknown CI fixture group: %s\n' "$suite" >&2; exit 2 ;;
esac
