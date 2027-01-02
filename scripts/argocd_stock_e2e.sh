#!/usr/bin/env bash
set -euo pipefail
umask 077

root=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")/.." && pwd)
work=$(mktemp -d)
binary=$(realpath -- "${DURPDEPLOY_E2E_BINARY:-$root/durpdeploy}")
report=${DURPDEPLOY_ARGOCD_STOCK_REPORT:-$root/artifacts/argocd-stock/proof.log}
runtime=${DURPDEPLOY_CONTAINER_RUNTIME:-docker}
release=https://github.com/kubernetes-sigs/kind/releases/download/v0.33.0
kind_digest=aee6151561422756b764a4ae28e7f44cda5af5a9eead3cc9985112b1de8d8e0d
kubectl_digest=6129359f4e1f3848a5572ccb0b26cf28b8ca08cef38c95a765b2f64a2c961a2f
chart_digest=9785aff67197402aab26d7ab3928ac8e611c292dacdee47f0e8ded16c2cd5a47
node=harbor.durp.info/dockerhub/kindest/node:v1.37.0@sha256:a1ed56cfb0e7b93589bdf97c8cd566405a265939e3620fc4f5de89adff580ae5
argo=harbor.durp.info/quay/argoproj/argocd:v3.6.1@sha256:296e3d74f449b2ce45265613fcb68c18ed7366488360c8ea32f5f2a93d2e5c54
redis=harbor.durp.info/dockerhub/library/redis:8.6.4-alpine@sha256:2cc044fc5a07c9b701f8f1255a309ae9ad7856e694ac03513bf3648c01e40763
argo_tag=${argo%@*}
redis_tag=${redis%@*}
cluster=
first_install=
download_pids=()
cache_dir=${ARGOCD_STOCK_CACHE_DIR:-$work}

cleanup() {
  local status=$?
  trap - EXIT
  if ((${#download_pids[@]})); then
    kill -TERM "${download_pids[@]}" 2>/dev/null || true
    wait "${download_pids[@]}" 2>/dev/null || true
    rm -f -- "$cache_dir"/.download.* 2>/dev/null || true
  fi
  if [[ -n $first_install ]]; then
    kill -TERM "$first_install" 2>/dev/null || true
    wait "$first_install" 2>/dev/null || true
  fi
  if [[ -n $cluster ]] &&
    ! bash "$root/scripts/argocd_stock_cleanup.sh" "$kind" "$cluster" "$work/$cluster.conf" &&
    ((status == 0)); then
    status=1
  fi
  rm -rf -- "$work"
  exit "$status"
}
trap cleanup EXIT
trap 'exit 130' INT
trap 'exit 143' TERM

download() {
  local url=$1 digest=$2 destination=$3 dir tmp
  if [[ -f $destination ]] &&
    printf '%s  %s\n' "$digest" "$destination" | sha256sum --check --status; then
    return 0
  fi
  dir=$(dirname -- "$destination")
  mkdir -p -- "$dir"
  tmp=$(mktemp "$dir/.download.XXXXXX")
  if ! curl --fail --silent --show-error --location --retry 2 --max-time 180 "$url" -o "$tmp" ||
    ! printf '%s  %s\n' "$digest" "$tmp" | sha256sum --check --status; then
    rm -f -- "$tmp"
    return 1
  fi
  mv -f -- "$tmp" "$destination"
}

if [[ -z ${ARGOCD_STOCK_KIND:-} ]]; then
  ARGOCD_STOCK_KIND=$cache_dir/kind
  download "$release/kind-linux-amd64" "$kind_digest" "$ARGOCD_STOCK_KIND" &
  download_pids+=("$!")
fi
if [[ -z ${ARGOCD_STOCK_KUBECTL:-} ]]; then
  ARGOCD_STOCK_KUBECTL=$cache_dir/kubectl
  download https://dl.k8s.io/release/v1.37.0/bin/linux/amd64/kubectl "$kubectl_digest" "$ARGOCD_STOCK_KUBECTL" &
  download_pids+=("$!")
fi
if [[ -z ${ARGOCD_STOCK_CHART:-} ]]; then
  ARGOCD_STOCK_CHART=$cache_dir/argo-cd.tgz
  download https://github.com/argoproj/argo-helm/releases/download/argo-cd-10.18.0/argo-cd-10.18.0.tgz "$chart_digest" "$ARGOCD_STOCK_CHART" &
  download_pids+=("$!")
fi
for pid in "${download_pids[@]}"; do
  wait "$pid"
done
download_pids=()
kind=$ARGOCD_STOCK_KIND
kubectl=$ARGOCD_STOCK_KUBECTL
chart=$ARGOCD_STOCK_CHART
[[ -x $kind ]] || chmod +x "$kind"
[[ -x $kubectl ]] || chmod +x "$kubectl"
printf '%s  %s\n' "$kind_digest" "$kind" "$kubectl_digest" "$kubectl" "$chart_digest" "$chart" |
  sha256sum --check --status

test -x "$binary"
mkdir -p -- "$(dirname -- "$report")"
export KIND_EXPERIMENTAL_PROVIDER=$runtime
kind_create=("$kind")
driver=(python3 -u "$root/scripts/argocd_stock_e2e_test.py")
if [[ $runtime == podman ]]; then
  export CONTAINERS_CONF_OVERRIDE=$work/containers.conf
  printf '[containers]\nkeyring = false\nlog_driver = "k8s-file"\n' > "$CONTAINERS_CONF_OVERRIDE"
  kind_create=(systemd-run --user --scope -p Delegate=yes "$kind")
  driver=(podman unshare --rootless-netns "${driver[@]}")
fi

cat > "$work/kind.yaml" <<EOF
kind: Cluster
apiVersion: kind.x-k8s.io/v1alpha4
networking:
  apiServerAddress: 127.0.0.1
containerdConfigPatches:
  - |-
    [plugins."io.containerd.grpc.v1.cri".containerd.runtimes.runc.options]
      NoNewKeyring = true
nodes:
  - role: control-plane
    image: $node
EOF

phase_started=$SECONDS
node_digests=$("$runtime" image inspect --format '{{json .RepoDigests}}' "${node%@*}" 2>/dev/null) || node_digests=''
if ! grep -Fq -- "@${node##*@}" <<<"$node_digests"; then
  "$runtime" pull "$node"
fi
cluster=dd-stock-$(basename "$work" | tr '[:upper:].' '[:lower:]-')
kubeconfig=$work/$cluster.conf
"${kind_create[@]}" create cluster --name "$cluster" --config "$work/kind.yaml" \
  --kubeconfig "$kubeconfig" --wait 120s
"$runtime" inspect "$cluster-control-plane" > "$work/$cluster.inspect.json"
gateway=$(python3 -c 'import json, sys; print(json.load(sys.stdin)[0]["NetworkSettings"]["Networks"]["kind"]["Gateway"])' \
  < "$work/$cluster.inspect.json")
timeout 30s openssl req -new -x509 -newkey rsa:2048 -nodes -days 1 \
  -subj "/CN=$gateway" -addext "subjectAltName=IP:$gateway" \
  -keyout "$work/fixture.key" -out "$work/fixture.pem" 2> "$work/certificate.log" || {
  echo 'Could not generate the ArgoCD fixture certificate.' >&2
  exit 1
}
tls_host=${gateway//./\\.}
printf 'CI_TIMING stock_phase=cluster seconds=%d\n' "$((SECONDS - phase_started))"

# Run Helm in its own process so cleanup can stop it before deleting the cluster.
install_instance() {
  local namespace=argocd-$1 install_crds=$2
  exec helm upgrade --install "$namespace" "$chart" --namespace "$namespace" --create-namespace \
    --kubeconfig "$kubeconfig" --wait --timeout 5m \
    --set "crds.install=$install_crds" \
    --set-string "global.image.repository=${argo_tag%:*}" \
    --set-string "global.image.tag=${argo#"${argo_tag%:*}:"}" \
    --set global.image.imagePullPolicy=IfNotPresent --set redis.image.imagePullPolicy=IfNotPresent \
    --set-string "redis.image.repository=${redis_tag%:*}" \
    --set-string "redis.image.tag=${redis#"${redis_tag%:*}:"}" \
    --set-string "configs.cm.installationID=$namespace" \
    --set-string 'configs.cm.accounts\.dd-stock=apiKey' \
    --set-file "configs.tls.certificates.$tls_host=$work/fixture.pem" \
    --set server.certificateSecret.enabled=true \
    --set-file "server.certificateSecret.crt=$work/fixture.pem" \
    --set-file "server.certificateSecret.key=$work/fixture.key" \
    --set dex.enabled=false --set notifications.enabled=false
}

phase_started=$SECONDS
install_instance a true &
first_install=$!
# The naming controller sets acceptedNames and the initial conditions together.
# Before that update, kubectl cannot evaluate a null conditions list.
for resource in applications appprojects applicationsets; do
  "$kubectl" --kubeconfig "$kubeconfig" wait --timeout=5m --for=create \
    --for=jsonpath='{.status.acceptedNames.plural}'="$resource" \
    --for=condition=Established "crd/$resource.argoproj.io"
done
(install_instance b false)
wait "$first_install"
first_install=
printf 'CI_TIMING stock_phase=instances seconds=%d\n' "$((SECONDS - phase_started))"

phase_started=$SECONDS
"${driver[@]}" "$work" "$binary" "$kubectl" "$cluster" 2>&1 | tee "$report"
printf 'CI_TIMING stock_phase=deployments seconds=%d\n' "$((SECONDS - phase_started))"
