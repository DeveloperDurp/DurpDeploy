#!/usr/bin/env bash
set -euo pipefail
destination=${1:?usage: install_helm_renderer.sh DIRECTORY}
version=v4.3.2
revision=8346aaa55e7161f7c547212d0a87f01367976727
case $(uname -m) in
  x86_64)
    checksum=25de411e020be591cb39e96b51878c87b7357b158e8773f66f3c7e2e41d96b20
    ;;
  aarch64)
    checksum=b3321d135f8a687a52e6e3a1d6bade667346d630625de660f5d98f7fb9fbc4af
    ;;
  *)
    echo "Helm rendering is not packaged for this architecture." >&2
    exit 1
    ;;
esac
verify() (
  local directory=$1
  cd -- "$directory"
  printf '%s  helm\n%s  helm-LICENSE\n' "$checksum" \
    881467e52efeb1807406134b0ec04b1c6f52dc9dc49382713ef9ac4e0cae42f8 | sha256sum -c -
)

if [[ -f $destination/helm && -f $destination/helm-LICENSE ]]; then
  verify "$destination"
  chmod 0755 "$destination/helm"
  exit 0
fi

# Resolve the renderer separately so its Kubernetes dependencies stay out of the server.
work=$(mktemp -d)
trap 'rm -rf -- "$work"' EXIT
(
  cd "$work"
  export GOTOOLCHAIN=go1.26.12 GOWORK=off CGO_ENABLED=0 GOOS=linux
  go mod init durpdeploy/renderer
  go mod edit -require="helm.sh/helm/v4@$version" -require=golang.org/x/net@v0.64.0
  printf 'helm.sh/helm/v4 %s h1:zdd8DgKTlLrlYIzdoAntDHLH0V3RkgNIpQ3yjzuD84M=\n' "$version" >go.sum
  go mod download helm.sh/helm/v4
  source_dir="$(go env GOMODCACHE)/helm.sh/helm/v4@$version"
  cat "$source_dir/go.sum" >>go.sum
  cp "$source_dir/LICENSE" helm-LICENSE
  go build -mod=mod -trimpath \
    -ldflags="-w -s -X helm.sh/helm/v4/internal/version.version=$version -X helm.sh/helm/v4/internal/version.gitCommit=$revision" \
    -o helm helm.sh/helm/v4/cmd/helm
)
verify "$work"
mkdir -p "$destination"
cp "$work/helm" "$work/helm-LICENSE" "$destination/"
chmod 0755 "$destination/helm"
