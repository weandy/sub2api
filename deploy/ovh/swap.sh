#!/bin/bash
# Used by both managed releases and existing rollback scripts under ovh-release.lock.
set -euo pipefail
container=$1
binary=$2
wanted=$3
port=$4
[[ $container =~ ^(sub2api|relay41-[a-f0-9]+-app)$ && $wanted =~ ^[a-f0-9]{7,40}$ && $port == 8080 ]]
previous="/app/sub2api.prev-$(date +%m%d%H%M%S)"

worker() {
    docker exec "$container" ps -o pid,ppid,args | awk '$2==1 && /\/app\/sub2api/ {print $1}' | sort -n | tail -1
}

old=$(worker)
[[ -n $old ]]
docker exec "$container" test ! -e "$previous"
docker cp -q "$binary" "$container:/app/sub2api.new"
docker exec -u 0 "$container" sh -ec 'chown sub2api:sub2api /app/sub2api.new && chmod 755 /app/sub2api.new'
version=$(docker exec "$container" /app/sub2api.new --version 2>&1)
if [[ $version != *"commit: $wanted"* ]]; then
    docker exec -u 0 "$container" rm /app/sub2api.new
    exit 1
fi
docker exec -u 0 "$container" sh -ec 'cp -p /app/sub2api "$1" && touch "$1" && mv /app/sub2api.new /app/sub2api' sh "$previous"

since=$(date -u +%Y-%m-%dT%H:%M:%S.%NZ)
docker kill -s HUP "$container" >/dev/null
for i in $(seq 200); do
    messages=$(docker logs --since "$since" "$container" 2>&1 | grep -E 'Blue-green switch complete|keeping current worker alive|aborting switch' || true)
    if [[ $messages == *"Blue-green switch complete"* ]]; then
        current=$(worker)
        if [[ -n $current && $current != "$old" ]] && docker exec "$container" wget -q -T 3 -O /dev/null "http://127.0.0.1:$port/health"; then
            echo "Worker $current is healthy. Draining $old. Rollback copy $previous"
            # Sort by mtime across year boundaries. Only rotate regular timestamped copies.
            docker exec -u 0 "$container" sh -ec '
                ls -1t /app/sub2api.prev-* | grep -E "^/app/sub2api[.]prev-[0-9]{10}$" |
                tail -n +3 | while read -r file; do
                    if [ -f "$file" ] && [ ! -L "$file" ] && [ "$file" != "$1" ]; then
                        rm -- "$file"
                    fi
                done
            ' sh "$previous" || echo "Rollback rotation deferred" >&2
            exit 0
        fi
    elif [[ -n $messages ]]; then
        break
    fi
    sleep 0.2
done
docker exec -u 0 "$container" mv "$previous" /app/sub2api
echo "Worker did not become ready. Restored binary." >&2
exit 1
