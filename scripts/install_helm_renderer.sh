#!/usr/bin/env bash
set -euo pipefail
destination=${1:?usage: install_helm_renderer.sh DIRECTORY}
version=4.3.2
case $(uname -m) in
  x86_64)
    arch=amd64
    checksum=d1c0278d46beab79582d7e50f5b3dc206944ba8e577cde618513fd07daa53983
    ;;
  aarch64)
    arch=arm64
    checksum=df31cb61680ef728f82c770e5280dd565617bee6b039d37e85c677288be4bbb0
    ;;
  *)
    echo "Helm rendering is not packaged for this architecture." >&2
    exit 1
    ;;
esac
work=$(mktemp -d)
trap 'rm -rf -- "$work"' EXIT
curl --disable --fail --silent --show-error --proto '=https' \
  --output "$work/helm.tgz" "https://get.helm.sh/helm-v${version}-linux-${arch}.tar.gz"
printf '%s  %s\n' "$checksum" "$work/helm.tgz" | sha256sum -c -
tar -xzf "$work/helm.tgz" -C "$work" "linux-${arch}/helm" "linux-${arch}/LICENSE"
mkdir -p "$destination"
cp "$work/linux-${arch}/helm" "$destination/helm"
chmod 0755 "$destination/helm"
cp "$work/linux-${arch}/LICENSE" "$destination/helm-LICENSE"
