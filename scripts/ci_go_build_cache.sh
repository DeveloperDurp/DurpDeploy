#!/usr/bin/env bash
# Readers only restore. Writers pass their build or vet command.
set -euo pipefail
saved=${CI_PROJECT_DIR:?}/.cache/go-test-build.tar
: "${GOCACHE:?}"

objects() (
    local directory=$1
    cd "$directory"
    find . -regextype posix-extended -maxdepth 2 -type f \
        -regex './[0-9a-f]{2}/[0-9a-f]{64}-[ad]' -print | LC_ALL=C sort
)

if [[ -f $saved ]]; then
    # Restore only regular Go objects. Never overwrite the image's objects.
    echo 'Restoring Go build objects into the CI image cache'
    python3 - "$saved" "$GOCACHE" <<'PY'
import os
import re
import shutil
import sys
import tarfile

with tarfile.open(sys.argv[1], "r:") as archive:
    for entry in archive:
        if not entry.isfile() or not re.fullmatch(r"\./[0-9a-f]{2}/[0-9a-f]{64}-[ad]", entry.name):
            sys.exit("Invalid Go build cache object")
        target = os.path.join(sys.argv[2], entry.name)
        os.makedirs(os.path.dirname(target), exist_ok=True)
        try:
            with open(target, "xb") as output, archive.extractfile(entry) as source:
                shutil.copyfileobj(source, output)
        except FileExistsError:
            continue
PY
    if (($#)); then exec "$@"; fi
    exit 0
fi
(($#)) || exit 0

# Save only objects added by this build. Go also touches old dependency files,
# so comparing modification times would copy most of the CI image cache.
lists=$(mktemp -d)
trap 'rm -rf -- "$lists"' EXIT
objects "$GOCACHE" > "$lists/before"
"$@"
objects "$GOCACHE" > "$lists/after"
mkdir -p "${saved%/*}"
cd "$GOCACHE"
LC_ALL=C comm -13 "$lists/before" "$lists/after" |
    tar --create --file="$saved" --hard-dereference --no-recursion --files-from=-
