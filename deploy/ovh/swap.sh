#!/bin/bash
# Used by both managed releases and existing rollback scripts under ovh-release.lock.
set -euo pipefail
container=$1
binary=$2
wanted=$3
port=$4
[[ $container =~ ^(sub2api|relay41-[a-f0-9]+-app)$ && $wanted =~ ^[a-f0-9]{7,40}$ && $port == 8080 ]]
here=$(dirname "$(readlink -f "$0")")
if [[ $container == sub2api ]]; then
    if [[ -z ${OVH_OPERATION:-} ]]; then
        exec python3 -B "$here/guard.py" legacy "$@"
    fi
    python3 -B "$here/guard.py" verify
fi
previous="/app/sub2api.prev-$(date +%m%d%H%M%S)-$(cat /proc/sys/kernel/random/uuid)"

# A PID can be starting or draining. Require one worker and a new healthy
# process identity. The managed publisher also verifies its /proc executable.
boot_id() {
    docker exec "$container" wget -S -q -T 3 -O /dev/null "http://127.0.0.1:$port/health" 2>&1 |
        awk 'tolower($1)=="x-sub2api-boot-id:" {print $2}'
}

workers() {
    docker exec "$container" ps -o pid,ppid,comm |
        awk '$2==1 && $3=="sub2api" {print $1}'
}

# Exit only between Docker operations, so recovery never races a pending write.
check_abort() {
    if [[ -n ${OVH_ABORT:-} && -e $OVH_ABORT ]]; then
        echo "Health probes failed; returning control to recovery" >&2
        exit 1
    fi
}

check_abort
checksum=$(sha256sum "$binary" | cut -d ' ' -f1)
old_boot=$(boot_id || true)
old_workers=$(workers)
docker exec "$container" test ! -e "$previous"
docker cp -q "$binary" "$container:/app/sub2api.new"
docker exec -u 0 "$container" sh -ec 'chown sub2api:sub2api /app/sub2api.new && chmod 755 /app/sub2api.new'
version=$(docker exec "$container" /app/sub2api.new --version 2>&1)
if ! python3 -B "$here/runtime.py" "$wanted" <<<"$version"; then
    docker exec -u 0 "$container" rm /app/sub2api.new
    exit 1
fi
check_abort
docker exec -u 0 "$container" sh -ec 'cp -p /app/sub2api "$1" && touch "$1" && mv /app/sub2api.new /app/sub2api' sh "$previous"

docker kill -s HUP "$container" >/dev/null
# Default READY timeout is 300s and long connections may drain for 600s.
# Leave the installed file under transaction control even after timeout.
deadline=$((SECONDS + 960))
while (( SECONDS < deadline )); do
    check_abort
    pid=$(workers)
    if [[ $pid =~ ^[0-9]+$ ]] && ! grep -Fxq "$pid" <<<"$old_workers" &&
        boot=$(boot_id) && [[ -n $boot && $boot != "$old_boot" ]] &&
        actual=$(docker exec -u sub2api "$container" sha256sum "/proc/$pid/exe" /app/sub2api) &&
        [[ $actual == "$checksum  /proc/$pid/exe"$'\n'"$checksum  /app/sub2api" && $(workers) == "$pid" ]]; then
        echo "Worker $pid is healthy. Rollback copy $previous"
        docker exec -u 0 "$container" sh -ec '
            ls -1t /app/sub2api.prev-* | grep -E "^/app/sub2api[.]prev-[0-9]{10}(-[0-9a-f-]{36})?$" |
            tail -n +3 | while read -r file; do
                if [ -f "$file" ] && [ ! -L "$file" ] && [ "$file" != "$1" ]; then
                    rm -- "$file"
                fi
            done
        ' sh "$previous" || echo "Rollback rotation deferred" >&2
        exit 0
    fi
    sleep 1
done
echo "No unique healthy replacement worker; recovery required" >&2
exit 1
