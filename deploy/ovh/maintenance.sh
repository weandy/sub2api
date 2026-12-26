#!/bin/bash
# Run outside release windows. Never touch other projects' Docker caches.
set -euo pipefail
here=$(dirname "$(readlink -f "$0")")
root=/root/sub2api-dev
"$here/release" gc
exec 8>>"$root/build.lock"
flock -n 8 || exit 0
exec 9>>"$root/deploy/ovh-release.lock"
flock -n 9 || exit 0
if pgrep -x 'go|compile|link|.*\.test' >/dev/null; then
    exit 0
fi
source "$root/env.sh"
[[ $(go env GOCACHE) == "$root/gocache" && ! -L "$root/gocache" ]]
if (( $(du -sm "$root/gocache" | cut -f1) > 4096 )); then
    go clean -cache
fi
# Restrict cleanup to stale ELF test executables from this build workspace.
while IFS= read -r -d '' file; do
    if [[ $(head -c 4 "$file") == $'\x7fELF' ]] && ! fuser "$file" >/dev/null 2>&1; then
        rm -- "$file"
    fi
done < <(find "$root/out" -xdev -maxdepth 2 -type f -links 1 -name '*.test' -mmin +1440 -print0)
