#!/usr/bin/env bash
set -euo pipefail
helper=$(dirname "${BASH_SOURCE[0]}")/ci_go_build_cache.sh
work=$(mktemp -d)
trap 'rm -rf -- "$work"' EXIT
export CI_PROJECT_DIR=$work GOCACHE=$work/image
saved=$work/.cache/go-test-build.tar
printf -v object '00/%064d' 0
mkdir -p "$GOCACHE/00"
echo image > "$GOCACHE/$object-a"

# A missing cache must not block readers or hide a failed compile.
bash "$helper"
status=0
bash "$helper" bash -c 'exit 7' || status=$?
[[ $status == 7 && ! -e $saved ]]

# A successful compile adds one object and touches an existing image entry.
bash "$helper" bash -ec '
    touch "$1-a" "$1.tmp"
    echo compiled > "$1-d"
' _ "$GOCACHE/$object"
[[ $(tar -tf "$saved") == "./$object-d" ]]
checksum=$(sha256sum "$saved")

# Another job can read the object without modifying the saved copy.
export GOCACHE=$work/reader
mkdir -p "$GOCACHE"
bash "$helper"
grep -qx compiled "$GOCACHE/$object-d"
echo private > "$GOCACHE/$object-d"
status=0
bash "$helper" bash -c 'exit 8' || status=$?
[[ $status == 8 ]]
grep -qx private "$GOCACHE/$object-d"
[[ $(sha256sum "$saved") == "$checksum" ]]

# A cache hit must not create unrelated files in the image cache.
tar -cf "$saved" -C "$work/image" "./$object.tmp"
if bash "$helper" 2>"$work/error"; then
    echo 'Expected the invalid object to fail cache restoration' >&2
    exit 1
fi
grep -qx 'Invalid Go build cache object' "$work/error"
[[ ! -e $GOCACHE/$object.tmp ]]
echo 'Go build cache isolation and failure propagation: PASS'
