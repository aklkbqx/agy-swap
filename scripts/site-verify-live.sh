#!/bin/sh
# Verify production serves exactly the Site commit it was deployed from: wait
# for VERSION, build the reported commit, then compare endpoints and every
# built file byte for byte. The commit must include tag vVERSION and be on main.
set -eu
version=${1:?usage: site-verify-live.sh VERSION}
base=${AGY_SITE_URL:-https://agy-swap.aklkbqx.com}
wait_seconds=${AGY_SITE_WAIT:-600}
root=$(cd "$(dirname "$0")/.." && pwd)
work=$(mktemp -d)
trap 'git -C "$root/site" worktree remove --force "$work/src" >/dev/null 2>&1 || true; rm -rf "$work"' EXIT
waited=0
until curl -fsS --max-time 10 "$base/?v=v$version" 2>/dev/null | grep -q "\"softwareVersion\": \"v$version\""; do
  if [ "$waited" -ge "$wait_seconds" ]; then
    echo "production never reported v$version within ${wait_seconds}s" >&2
    exit 1
  fi
  sleep 10
  waited=$((waited + 10))
done

# A unique query avoids an edge copy left by an earlier deploy of this version.
metadata=$(curl -fsS --max-time 10 "$base/version.json?t=$(date +%s)")
ref=$(printf '%s\n' "$metadata" | sed -nE 's/.*"release": *"([0-9a-f]{7,40})".*/\1/p')
if [ -n "$ref" ]; then
  refuse() {
    echo "production reports commit $ref, which $1" >&2
    exit 1
  }
  git -C "$root/site" fetch --quiet origin main
  git -C "$root/site" rev-parse --verify --quiet "$ref^{commit}" >/dev/null || refuse "is not in the Site repository"
  git -C "$root/site" merge-base --is-ancestor "v$version" "$ref" || refuse "does not include tag v$version"
  git -C "$root/site" merge-base --is-ancestor "$ref" origin/main || refuse "is not on main"
else
  ref=v$version
  echo "production reports no commit; comparing with tag $ref"
fi

git -C "$root/site" worktree add --detach "$work/src" "$ref" >/dev/null
(cd "$work/src" && bun install --frozen-lockfile >/dev/null && bun run build >/dev/null)
cd "$root"
go run ./cmd/releasetool verify-live "$version" "$work/src/dist/client" "$base"
echo "Live site matches the v$version build of $ref ($base)"
