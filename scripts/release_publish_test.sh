#!/usr/bin/env bash
# Called by release_images_test.sh with its real Git and OCI fixtures.
set -euo pipefail
root=$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)
work=${1:?}
export RELEASE_PUBLISH_TEST_WORK="$work"
older=${2:?}
newer=${CI_COMMIT_SHA:?}
engine=${DURPDEPLOY_CONTAINER_RUNTIME:-docker}
real_skopeo=$(command -v skopeo)
transport=$(mktemp -d)
registry=
cleanup() {
	local result=$?
	if [[ -n "$registry" ]]; then
		if [[ "$result" != 0 ]]; then
			"$engine" logs "$registry" >&2
		fi
		"$engine" rm -f "$registry" > /dev/null
	fi
	rm -rf "$transport"
}
trap cleanup EXIT
cat > "$transport/config.yml" <<'YAML'
version: 0.1
database:
  enabled: false
log:
  level: error
storage:
  filesystem:
    rootdirectory: /tmp/data
http:
  addr: :5000
YAML
chmod 755 "$transport"
chmod 644 "$transport/config.yml"
registry=$("$engine" run -d --user 0 --entrypoint /usr/bin/registry \
	-p 127.0.0.1::5000 --tmpfs /tmp \
	-v "$transport/config.yml:/config.yml:ro,Z" \
	harbor.durp.info/gitlab/gitlab-org/build/cng/gitlab-container-registry@sha256:d275d58502f89db09a5d6eda50862e9ad8621bc4ea924570b667f7e1a65e1264 \
	serve /config.yml)
port=$("$engine" port "$registry" 5000/tcp | sed 's/.*://')
export TEST_REGISTRY="localhost:$port/release-test"
export TEST_GITLAB_REGISTRY="localhost:$port/gitlab-release-test"
ready=false
for _ in {1..50}; do
	if curl -fsS "http://localhost:$port/v2/" > /dev/null 2>&1; then
		ready=true
		break
	fi
	sleep 0.1
done
[[ "$ready" == true ]]
mkdir -p "$transport/bin"
export TEST_SKOPEO="$real_skopeo"
export TEST_ENGINE="$engine"
if [[ "$engine" == docker ]]; then
	export TEST_DOCKER
	TEST_DOCKER=$(command -v docker)
fi
cat > "$transport/bin/skopeo" <<'SH'
#!/usr/bin/env bash
set -euo pipefail
operation=$1
shift
arguments=()
for argument in "$@"; do
	argument=${argument//ghcr.io\/fixture\/project/$TEST_REGISTRY}
	arguments+=("${argument//registry.gitlab.example\/fixture\/project/$TEST_GITLAB_REGISTRY}")
done
case "$operation" in
  copy) flags=(--src-tls-verify=false --dest-tls-verify=false) ;;
  inspect|list-tags) flags=(--tls-verify=false) ;;
  *) exit 1 ;;
esac
exec "$TEST_SKOPEO" "$operation" "${flags[@]}" "${arguments[@]}"
SH
cat > "$transport/bin/docker" <<'SH'
#!/usr/bin/env bash
set -euo pipefail
if [[ $1 == login ]]; then
	[[ $(cat) == fixture-token ]]
	exit 0
fi
arguments=()
for argument in "$@"; do
	argument=${argument//ghcr.io\/fixture\/project/$TEST_REGISTRY}
	arguments+=("${argument//registry.gitlab.example\/fixture\/project/$TEST_GITLAB_REGISTRY}")
done
if [[ "$TEST_ENGINE" == docker ]]; then
	exec "$TEST_DOCKER" "${arguments[@]}"
fi
exec "$TEST_ENGINE" run --rm --network host --entrypoint docker \
	harbor.durp.info/dockerhub/library/docker@sha256:1a4c7cb63513f349bdad01fcc6e0f3f2f67d37b9da86f14dc0d4a0942eecda00 "${arguments[@]}"
SH
chmod +x "$transport/bin/"*
export PATH="$transport/bin:$PATH"
unset CI_FULL_TESTS HTTPS_SECURITY_ONLY CI_COMMIT_TAG CI_COMMIT_BRANCH \
	CI_COMMIT_REF_PROTECTED CI_PIPELINE_SOURCE
export CI_DEFAULT_BRANCH=main
export REGISTRY_OWNER=fixture IMAGE_NAME=project IS_RELEASE=false
export CI_REGISTRY_IMAGE=registry.gitlab.example/fixture/project
unrelated_tree=$(git rev-parse "$older^{tree}")
unrelated=$(printf 'unrelated commit\n' | git commit-tree "$unrelated_tree")

# Uneligible pipelines must never publish or promote latest.
export CI_COMMIT_SHA="$older"
for rejected in \
	'CI_COMMIT_REF_PROTECTED=false CI_PIPELINE_SOURCE=push CI_COMMIT_BRANCH=main IS_RELEASE=false' \
	'CI_COMMIT_REF_PROTECTED=true CI_PIPELINE_SOURCE=merge_request_event CI_COMMIT_BRANCH=main IS_RELEASE=false' \
	'CI_COMMIT_REF_PROTECTED=true CI_PIPELINE_SOURCE=schedule CI_COMMIT_BRANCH=main IS_RELEASE=false' \
	'CI_COMMIT_REF_PROTECTED=true CI_PIPELINE_SOURCE=push CI_COMMIT_BRANCH=feature/other IS_RELEASE=false' \
	'CI_COMMIT_REF_PROTECTED=true CI_PIPELINE_SOURCE=web CI_COMMIT_BRANCH=main CI_FULL_TESTS=true IS_RELEASE=false' \
	'CI_COMMIT_REF_PROTECTED=true CI_PIPELINE_SOURCE=web CI_COMMIT_BRANCH=main HTTPS_SECURITY_ONLY=true IS_RELEASE=false'; do
	read -ra rejected_env <<< "$rejected"
	if env "${rejected_env[@]}" software_version="$BUILD_VERSION" build_number="$BUILD_NUMBER" \
		is_release=false version=v0.0.0-dev.1_untrusted \
		GHCR_TOKEN=fixture-token GHCR_USER=fixture CI_REGISTRY_PASSWORD=fixture-token \
		CI_REGISTRY=registry.gitlab.example CI_REGISTRY_USER=fixture \
		bash "$root/scripts/ci_publish.sh" images > "$transport/rejected.log" 2>&1; then
		echo "Untrusted pipeline was accepted by ci_publish.sh: $rejected" >&2
		exit 1
	fi
	env "${rejected_env[@]}" bash "$root/scripts/publish_release_images.sh" "$work/verified" v0.0.0-dev.0_unpromoted
	if skopeo list-tags docker://ghcr.io/fixture/project |
		jq -e '.Tags | index("latest") != null' > /dev/null; then
		echo "Uneligible pipeline promoted latest: $rejected" >&2
		exit 1
	fi
done
echo 'PASS: merge request, scheduled, unprotected, full-test, and feature pipelines never promote latest'

# Given verified image archives on protected main, publish and promote latest.
publish_current_pipeline() {
	CI_COMMIT_REF_PROTECTED=true \
		software_version="$BUILD_VERSION" build_number="$BUILD_NUMBER" \
		GHCR_TOKEN=fixture-token GHCR_USER=fixture CI_REGISTRY_PASSWORD=fixture-token \
		CI_REGISTRY=registry.gitlab.example CI_REGISTRY_USER=fixture \
		bash "$root/scripts/ci_publish.sh" images
}
CI_PIPELINE_SOURCE=push CI_COMMIT_BRANCH=main is_release=false \
	version=v0.0.0-dev.1_g111111111111 publish_current_pipeline
skopeo inspect --raw docker://ghcr.io/fixture/project:v0.0.0-dev.1_g111111111111 > "$transport/main-index.json"
skopeo inspect --raw docker://ghcr.io/fixture/project:latest > "$transport/main-latest.json"
cmp "$transport/main-index.json" "$transport/main-latest.json"
jq -e --arg older "$older" \
	'.annotations["org.opencontainers.image.revision"] == $older and .annotations["info.durpdeploy.release"] == "false"' \
	"$transport/main-latest.json" > /dev/null
skopeo inspect --raw "docker://$CI_REGISTRY_IMAGE:latest" > "$transport/gitlab-main-latest.json"
cmp "$transport/main-index.json" "$transport/gitlab-main-latest.json"
# shellcheck disable=SC2043 # Intentional loop structure for release arch list.
for arch in amd64; do
	expected="sha256:$(sha256sum "$work/verified/$arch/manifest.json" | cut -d ' ' -f 1)"
	jq -e --arg arch "$arch" --arg digest "$expected" \
		'any(.manifests[]; .platform.architecture == $arch and .digest == $digest)' \
		"$transport/main-index.json" > /dev/null
done
echo 'PASS: protected main publication promotes verified latest in both registries'
echo 'PASS: main publication uses the current pipeline image without MR artifacts or remote branch refs'

# Newer protected main advances latest; older or unrelated main commits cannot roll it back.
export CI_COMMIT_SHA="$newer"
CI_COMMIT_REF_PROTECTED=true CI_PIPELINE_SOURCE=web CI_COMMIT_BRANCH=main IS_RELEASE=false \
	bash "$root/scripts/publish_release_images.sh" "$work/verified" v0.0.0-dev.2_g222222222222
skopeo inspect --raw docker://ghcr.io/fixture/project:latest |
	jq -e --arg newer "$newer" \
		'.annotations["org.opencontainers.image.revision"] == $newer and .annotations["info.durpdeploy.release"] == "false"' \
		> /dev/null
export CI_COMMIT_SHA="$older"
CI_COMMIT_REF_PROTECTED=true CI_PIPELINE_SOURCE=push CI_COMMIT_BRANCH=main IS_RELEASE=false \
	bash "$root/scripts/publish_release_images.sh" "$work/verified" v0.0.0-dev.1_retry
export CI_COMMIT_SHA="$unrelated"
CI_COMMIT_REF_PROTECTED=true CI_PIPELINE_SOURCE=push CI_COMMIT_BRANCH=main IS_RELEASE=false \
	bash "$root/scripts/publish_release_images.sh" "$work/verified" v0.0.0-dev.9_unrelated
skopeo inspect --raw docker://ghcr.io/fixture/project:latest |
	jq -e --arg newer "$newer" \
		'.annotations["org.opencontainers.image.revision"] == $newer and .annotations["info.durpdeploy.release"] == "false"' \
		> /dev/null
echo 'PASS: protected main advances latest monotonically and rejects older or unrelated revisions'

# A protected tagged release supersedes a main development latest, even from an earlier commit.
export CI_COMMIT_SHA="$older"
CI_PIPELINE_SOURCE=push CI_COMMIT_TAG=v1.0.0 is_release=true version=v1.0.0 publish_current_pipeline
skopeo inspect --raw docker://ghcr.io/fixture/project:v1.0.0 > "$transport/index.json"
skopeo inspect --raw docker://ghcr.io/fixture/project:latest > "$transport/release-latest.json"
cmp "$transport/index.json" "$transport/release-latest.json"
jq -e --arg older "$older" \
	'.annotations["org.opencontainers.image.revision"] == $older and .annotations["info.durpdeploy.release"] == "true"' \
	"$transport/release-latest.json" > /dev/null
echo 'PASS: real registry retains the scanned AMD64 platform digest and tagged release supersedes main latest'

# Once latest points to a tagged release, subsequent main dev builds publish version tags without replacing latest.
export CI_COMMIT_SHA="$newer"
CI_COMMIT_REF_PROTECTED=true CI_PIPELINE_SOURCE=push CI_COMMIT_BRANCH=main IS_RELEASE=false \
	bash "$root/scripts/publish_release_images.sh" "$work/verified" v0.0.0-dev.3_postrelease
skopeo inspect --raw docker://ghcr.io/fixture/project:v0.0.0-dev.3_postrelease |
	jq -e --arg newer "$newer" \
		'.annotations["org.opencontainers.image.revision"] == $newer and .annotations["info.durpdeploy.release"] == "false"' \
		> /dev/null
skopeo inspect --raw docker://ghcr.io/fixture/project:latest |
	jq -e --arg older "$older" \
		'.annotations["org.opencontainers.image.revision"] == $older and .annotations["info.durpdeploy.release"] == "true"' \
		> /dev/null
echo 'PASS: main development builds do not overwrite a tagged release latest'

# Given a normalized SemVer build tag, publish the same scanned manifests.
export CI_COMMIT_SHA="$older" IS_RELEASE=true CI_COMMIT_REF_PROTECTED=true CI_PIPELINE_SOURCE=push
CI_COMMIT_TAG=v1.0.0+build.4 bash "$root/scripts/publish_release_images.sh" "$work/verified" v1.0.0_build.4
skopeo inspect --raw docker://ghcr.io/fixture/project:v1.0.0_build.4 > "$transport/build.json"
cmp "$transport/index.json" "$transport/build.json"
echo 'PASS: normalized SemVer build metadata publishes the scanned images'

# Given a newer release already exists, an older publisher cannot replace latest.
export CI_COMMIT_SHA="$newer"
CI_COMMIT_TAG=v1.0.0-build.4 bash "$root/scripts/publish_release_images.sh" "$work/verified" v1.0.0-build.4
skopeo inspect --raw docker://ghcr.io/fixture/project:v1.0.0-build.4 |
	jq -e --arg newer "$newer" '.annotations["org.opencontainers.image.revision"] == $newer' > /dev/null
skopeo inspect --raw docker://ghcr.io/fixture/project:v1.0.0_build.4 |
	jq -e --arg older "$older" '.annotations["org.opencontainers.image.revision"] == $older' > /dev/null
echo 'PASS: build metadata and prerelease tags publish separate source revisions'
CI_COMMIT_TAG=v2.0.0 bash "$root/scripts/publish_release_images.sh" "$work/verified" v2.0.0
export CI_COMMIT_SHA="$older"
CI_COMMIT_TAG=v1.1.0 bash "$root/scripts/publish_release_images.sh" "$work/verified" v1.1.0
skopeo inspect --raw docker://ghcr.io/fixture/project:latest |
	jq -e --arg newer "$newer" '.annotations["org.opencontainers.image.revision"] == $newer' > /dev/null
echo 'PASS: an older publisher cannot roll back latest'

# Given an immutable version exists, another source revision cannot replace it.
if CI_COMMIT_TAG=v2.0.0 bash "$root/scripts/publish_release_images.sh" "$work/verified" v2.0.0 > "$transport/conflict.log" 2>&1; then
	echo 'An existing version was overwritten.' >&2
	exit 1
fi
skopeo inspect --raw docker://ghcr.io/fixture/project:v2.0.0 |
	jq -e --arg newer "$newer" '.annotations["org.opencontainers.image.revision"] == $newer' > /dev/null
echo 'PASS: existing version tags reject different images'

# The second registry receives the same verified platform and index bytes.
CI_COMMIT_TAG=v1.0.0 bash "$root/scripts/publish_release_images.sh" "$work/verified" v1.0.0 "$CI_REGISTRY_IMAGE"
skopeo inspect --raw "docker://$CI_REGISTRY_IMAGE:v1.0.0" > "$transport/gitlab.json"
cmp "$transport/index.json" "$transport/gitlab.json"
if CI_COMMIT_TAG=v1.0.0 bash "$root/scripts/publish_release_images.sh" "$work/verified" v1.0.0 registry.other.example/project \
  > "$transport/unrelated.log" 2>&1; then
	echo 'An unrelated publication target was accepted.' >&2
	exit 1
fi
echo 'PASS: both registries retain identical verified image indexes'

export TEST_HELM
TEST_HELM=$(command -v helm)
unset REGISTRY_OWNER IMAGE_NAME GHCR_TOKEN GHCR_USER
cat > "$transport/bin/helm" <<'SH'
#!/usr/bin/env bash
set -euo pipefail
arguments=()
for argument in "$@"; do
  if [[ $argument == *ghcr.io* ]]; then
    echo 'Chart publication tried to access GHCR.' >&2
    exit 1
  fi
  arguments+=("${argument//registry.gitlab.example\/fixture\/project/$TEST_GITLAB_REGISTRY}")
done
case $1 in push|pull) arguments+=(--plain-http) ;; esac
exec "$TEST_HELM" "${arguments[@]}"
SH
chmod +x "$transport/bin/helm"
mkdir -p "$work/chart"
printf 'apiVersion: v2\nname: durpdeploy\nversion: 1.2.3\n' > "$work/chart/Chart.yaml"
helm package "$work/chart" --destination "$work"
export CHART_REPO=charts
bash "$root/scripts/publish_release_chart.sh" "$work/durpdeploy-1.2.3.tgz" 1.2.3
printf 'apiVersion: v2\nname: durpdeploy\nversion: 1.2.3+build.4\n' > "$work/chart/Chart.yaml"
helm package "$work/chart" --destination "$work"
bash "$root/scripts/publish_release_chart.sh" "$work/durpdeploy-1.2.3+build.4.tgz" 1.2.3+build.4
echo 'PASS: GitLab retains identical Helm package bytes without GHCR credentials'
