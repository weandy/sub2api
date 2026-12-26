#!/bin/bash
# Bound each class of artifacts independently, reporting every failed phase.
set -euo pipefail
here=$(dirname "$(readlink -f "$0")")
root=/root/sub2api-dev
status=0
"$here/release" gc || status=1
exec 8>>"$root/build.lock"
flock -n 8 || exit "$status"
exec 9>>"$root/deploy/ovh-release.lock"
flock -n 9 || exit "$status"
if pgrep -x 'go|compile|link|.*\.test' >/dev/null; then
    exit "$status"
else
    [[ $? == 1 ]] || exit 1
fi
(
    set -e
    source "$root/env.sh" || exit 1
    [[ $(go env GOCACHE) == "$root/gocache" && ! -L "$root/gocache" ]] || exit 1
    size=$(du -sm "$root/gocache" | cut -f1) || exit 1
    if (( size > 4096 )); then
        go clean -cache
    fi
) || status=1
python3 -B "$here/retention.py" "$root/out" || status=1
exit "$status"
