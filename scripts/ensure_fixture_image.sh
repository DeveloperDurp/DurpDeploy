#!/usr/bin/env bash
# Resolve a fixture image once per private runtime, without changing app pulls.
set -euo pipefail
image=${1:?usage: ensure_fixture_image.sh IMAGE ENGINE [ENGINE_OPTIONS...]}
shift
if "$@" image inspect "$image" >/dev/null 2>&1; then
  exit 0
fi
if [[ ${GITLAB_CI:-} != true ]]; then
  exec "$@" pull "$image" >/dev/null
fi

for delay in 0 3 9; do
  if ((delay > 0)); then
    printf 'Retrying fixture image %s in %ss\n' "$image" "$delay" >&2
    sleep "$delay"
  fi
  status=0
  timeout --kill-after=5s 120s "$@" pull "$image" >/dev/null || status=$?
  if ((status == 0)); then exit 0; fi
done
exit "$status"
