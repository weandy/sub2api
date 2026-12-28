#!/bin/bash
# The caller holds the release lock and owns this temporary workspace.
set -euo pipefail
input=$1
sha=$2
old=$3
seed=$4
work=$PWD
here=$(dirname "$(readlink -f "$0")")
source /root/sub2api-dev/env.sh

cd "$input"
sha256sum -c SHA256SUMS
for file in "$sha.bundle" ui.tar.gz; do
    grep -Eq "^[0-9a-fA-F]{64} [ *](\./)?${file//./\\.}$" SHA256SUMS
done

cd "$work"
git clone -q --local --no-checkout "$seed" src
git -C src fetch -q "$input/$sha.bundle" HEAD
test "$(git -C src rev-parse --short=9 FETCH_HEAD)" = "$sha"
git -C src merge-base --is-ancestor "$old" FETCH_HEAD
git -C src checkout -q --detach FETCH_HEAD
test -z "$(git -C src status --porcelain)"

dist=src/backend/internal/web/dist
mkdir -p "$dist"
python3 -B "$here/ui.py" "$input/ui.tar.gz" --unpack "$dist" --commit "$(git -C src rev-parse HEAD)"
python3 -B -m unittest discover -s src/deploy/openresty -p 'test*.py'
cd src/backend
version=$(cat cmd/server/VERSION)
test "$version" = "$5"
export GOPROXY=off CGO_ENABLED=0 GOMEMLIMIT=1800MiB GOMAXPROCS=2
stamp=$(date -u +%Y-%m-%dT%H:%M:%SZ)
nice -n 10 go build -mod=readonly -p=2 -tags embed -trimpath \
    -ldflags="-s -w -X main.Version=$version-gpt62 -X main.Commit=$sha-gpt62 -X main.Date=$stamp -X main.BuildType=release" \
    -o "$work/sub2api" ./cmd/server

# Only retain Git objects, so the next incremental bundle has its prerequisites.
git -C "$seed" fetch -q "$work/src" "HEAD:refs/heads/build-$sha"
