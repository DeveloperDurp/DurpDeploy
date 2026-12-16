#!/usr/bin/env bash
# Docker can miss a node exit event during deletion on a busy runner.
set -euo pipefail
kind=${1:?missing kind binary}
cluster=${2:?missing fixture cluster}
kubeconfig=${3:?missing fixture kubeconfig}
runtime=${KIND_EXPERIMENTAL_PROVIDER:?missing kind provider}
[[ $cluster == dd-stock-* ]] || exit 2

for attempt in 1 2 3; do
  if timeout --kill-after=5s 60s "$kind" delete cluster --name "$cluster" --kubeconfig "$kubeconfig" &&
    nodes=$(timeout --kill-after=5s 10s "$runtime" ps -aq --filter "label=io.x-k8s.kind.cluster=$cluster") &&
    [[ -z $nodes ]]; then
    exit 0
  fi
  printf 'Cannot confirm removal of %s on attempt %s\n' "$cluster" "$attempt" >&2
  if ((attempt < 3)); then sleep "$attempt"; fi
done
exit 1
