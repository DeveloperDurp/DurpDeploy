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
clusters=()

cleanup() {
  local status=$? cluster
  trap - EXIT
  for cluster in "${clusters[@]}"; do
    if ! "$kind" delete cluster --name "$cluster" --kubeconfig "$work/$cluster.conf"; then
      status=1
    fi
  done
  rm -rf -- "$work"
  exit "$status"
}
trap cleanup EXIT
trap 'exit 130' INT
trap 'exit 143' TERM

download() {
  local url=$1 digest=$2 destination=$3
  curl --fail --silent --show-error --location --retry 2 --max-time 180 "$url" -o "$destination"
  printf '%s  %s\n' "$digest" "$destination" | sha256sum --check --status
}

if [[ -z ${ARGOCD_STOCK_KIND:-} ]]; then
  ARGOCD_STOCK_KIND=$work/kind
  download "$release/kind-linux-amd64" "$kind_digest" "$ARGOCD_STOCK_KIND"
  chmod +x "$ARGOCD_STOCK_KIND"
fi
kind=$ARGOCD_STOCK_KIND
printf '%s  %s\n' "$kind_digest" "$kind" | sha256sum --check --status

if [[ -z ${ARGOCD_STOCK_KUBECTL:-} ]]; then
  ARGOCD_STOCK_KUBECTL=$work/kubectl
  download https://dl.k8s.io/release/v1.37.0/bin/linux/amd64/kubectl "$kubectl_digest" "$ARGOCD_STOCK_KUBECTL"
  chmod +x "$ARGOCD_STOCK_KUBECTL"
fi
kubectl=$ARGOCD_STOCK_KUBECTL

chart=${ARGOCD_STOCK_CHART:-$work/argo-cd.tgz}
if [[ -z ${ARGOCD_STOCK_CHART:-} ]]; then
  download https://github.com/argoproj/argo-helm/releases/download/argo-cd-10.18.0/argo-cd-10.18.0.tgz "$chart_digest" "$chart"
fi
printf '%s  %s\n' "$chart_digest" "$chart" | sha256sum --check --status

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

# Use local images when present and load both controller images into each node.
for image in "$node" "$argo" "$redis"; do
  if ! "$runtime" image inspect --format '{{json .RepoDigests}}' "${image%@*}" 2>/dev/null | \
    grep -Fq -- "@${image##*@}"; then
    "$runtime" pull "$image"
  fi
done
"$runtime" tag "$argo" "$argo_tag"
"$runtime" tag "$redis" "$redis_tag"
if [[ $runtime == podman ]]; then
  podman save --multi-image-archive -o "$work/controllers.tar" "$argo_tag" "$redis_tag"
else
  docker save -o "$work/controllers.tar" "$argo_tag" "$redis_tag"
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

for instance in a b; do
  cluster=dd-stock-$(basename "$work" | tr '[:upper:].' '[:lower:]-')-$instance
  clusters+=("$cluster")
  kubeconfig=$work/$cluster.conf
  "${kind_create[@]}" create cluster --name "$cluster" --config "$work/kind.yaml" \
    --kubeconfig "$kubeconfig" --wait 120s
  "$kind" load image-archive "$work/controllers.tar" --name "$cluster"
  helm upgrade --install argocd "$chart" --namespace argocd --create-namespace \
    --kubeconfig "$kubeconfig" --wait --timeout 5m \
    --set-string "global.image.repository=${argo_tag%:*}" --set-string global.image.tag=v3.6.1 \
    --set global.image.imagePullPolicy=IfNotPresent --set redis.image.imagePullPolicy=IfNotPresent \
    --set-string "redis.image.repository=${redis_tag%:*}" --set-string redis.image.tag=8.6.4-alpine \
    --set dex.enabled=false --set notifications.enabled=false
  "$runtime" inspect "$cluster-control-plane" > "$work/$cluster.inspect.json"
done

"${driver[@]}" "$work" "$binary" "$kubectl" "${clusters[@]}" 2>&1 | tee "$report"
