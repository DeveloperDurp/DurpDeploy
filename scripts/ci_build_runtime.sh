#!/usr/bin/env bash
# Refresh the shared CI runtime from the protected default branch.
set -euo pipefail
[[ ${GITLAB_CI:-} == true &&
  (${CI_PIPELINE_SOURCE:-} == web || ${CI_PIPELINE_SOURCE:-} == api) &&
  ${CI_RUNTIME_REFRESH:-} == true && ${CI_COMMIT_REF_PROTECTED:-} == true &&
  ${CI_COMMIT_BRANCH:?} == "${CI_DEFAULT_BRANCH:?}" &&
  ${CI_PROJECT_PATH:-} == durfy/apps/durpdeploy ]]

ready=false
for _ in {1..60}; do
  if docker info >/dev/null 2>&1; then ready=true; break; fi
  sleep 1
done
[[ $ready == true ]] || { echo 'CI Docker daemon did not become ready.' >&2; exit 1; }

browser=durpdeploy-ci-browser:local
repository=${CI_REGISTRY_IMAGE:?}/ci
image="$repository:toolchain-${CI_COMMIT_SHORT_SHA:?}-${CI_PIPELINE_ID:?}"
# Use the daemon's default builder so the second build can resolve the local base.
docker build --pull --platform linux/amd64 -f Dockerfile.mobile-browser -t "$browser" .
docker build --platform linux/amd64 --build-arg "BROWSER_IMAGE=$browser" \
  -f Dockerfile.ci -t "$image" .
docker run --rm "$image" bash -ec 'go version; node --version; docker --version; podman --version'

printf '%s' "${CI_REGISTRY_PASSWORD:?}" |
  docker login "${CI_REGISTRY:?}" -u "${CI_REGISTRY_USER:?}" --password-stdin
trap 'docker logout "$CI_REGISTRY" >/dev/null' EXIT
docker push "$image"
digest=$(docker image inspect --format '{{index .RepoDigests 0}}' "$image")
[[ $digest == "$repository@sha256:"* && ${digest##*@sha256:} =~ ^[0-9a-f]{64}$ ]]
mkdir -p artifacts
printf 'CI_RUNTIME_IMAGE=%s\n' "$digest" | tee artifacts/runtime.env
