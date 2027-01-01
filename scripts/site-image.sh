#!/bin/sh
# The production site image: one static Nginx container, no demo gateway.
#   preview                 build this checkout, serve it on 127.0.0.1:$AGY_SITE_PORT
#   release VERSION [--push] build a clean checkout of tag vVERSION, smoke-test it,
#                           and with --push publish :vVERSION-COMMIT and :latest.
# Ship updates the rolling :latest tag via start-first rollouts. Nothing here connects to the server.
set -eu
repo=ghcr.io/aklkbqx/agy-swap-site
port=${AGY_SITE_PORT:-4796}
root=$(cd "$(dirname "$0")/.." && pwd)
container=agy-swap-site-local

smoke() { # IMAGE VERSION
  docker rm -f "$container" >/dev/null 2>&1 || true
  docker run -d --rm --name "$container" --platform linux/amd64 -p "127.0.0.1:$port:8080" "$1" >/dev/null
  base="http://127.0.0.1:$port"
  tries=0
  until curl -fsS "$base/healthz" >/dev/null 2>&1; do
    tries=$((tries + 1)); [ "$tries" -lt 30 ] || { echo "site never became healthy" >&2; return 1; }
    sleep 1
  done
  for path in / /ko/ /install.html /guides/ /guides/antigravity-quota-limits/ /compare/ /security/ /commands/ /llms-full.txt /og-panorama.png /og-install.png /og-guides.png /sitemap.xml /robots.txt /version.json; do
    code=$(curl -s -o /dev/null -w '%{http_code}' "$base$path"); [ "$code" = 200 ] || { echo "$path returned $code" >&2; return 1; }
  done
  curl -fsS "$base/version.json" | grep -Eq "\"version\"[[:space:]]*:[[:space:]]*\"$2\"" || { echo "/version.json does not report version $2" >&2; return 1; }
  for path in /install.sh /install.ps1; do
    code=$(curl -s -o /dev/null -w '%{http_code}' "$base$path"); [ "$code" = 302 ] || { echo "$path returned $code, want 302" >&2; return 1; }
    curl -s -o /dev/null -w '%{redirect_url}' "$base$path" | grep -Fq "/agy-swap/v$2$path" || { echo "$path does not redirect to the v$2 installer" >&2; return 1; }
  done
  code=$(curl -s -o /dev/null -w '%{http_code}' "$base/demo/ws"); [ "$code" = 404 ] || { echo "/demo/ws returned $code, want 404" >&2; return 1; }
  code=$(curl -s -o /dev/null -w '%{http_code}' "$base/install"); [ "$code" = 301 ] || { echo "/install returned $code, want 301" >&2; return 1; }
  curl -fsSL "$base/install" | grep -q "<title>Install agy-swap" || { echo "/install does not lead to the install page" >&2; return 1; }
  code=$(curl -s -o /dev/null -w '%{http_code}' "$base/no-such-page"); [ "$code" = 404 ] || { echo "/no-such-page returned $code, want 404" >&2; return 1; }
  code=$(curl -s -o /dev/null -w '%{http_code}' -H 'Accept-Encoding: gzip' -H 'Range: bytes=0-1' "$base/media/switch.mp4"); [ "$code" = 206 ] || { echo "/media/switch.mp4 range returned $code, want 206" >&2; return 1; }
  if curl -fsSI -H 'Accept-Encoding: gzip' "$base/media/switch.mp4" | grep -iq '^content-encoding:'; then
    echo "/media/switch.mp4 must not be compressed" >&2; return 1
  fi
  curl -fsS "$base/" | grep -q "\"softwareVersion\": \"v$2\"" || { echo "page does not report v$2" >&2; return 1; }
}

case "${1:-}" in
  preview)
    version=$(node -e "console.log(require(process.argv[1]).version)" "$root/site/package.json")
    (cd "$root/site" && bun install --frozen-lockfile && bun run build)
    docker buildx build --platform linux/amd64 --load -t agy-swap-site:preview "$root/site"
    smoke agy-swap-site:preview "$version"
    echo "Production-equivalent preview: http://127.0.0.1:$port  (stop: docker rm -f $container)"
    ;;
  release)
    version=${2:?usage: site-image.sh release VERSION [--push]}
    push=${3:-}
    # The pushed site makes this version the default download, so its files must exist first.
    if [ "$push" = --push ]; then
      (cd "$root" && go run ./cmd/releasetool verify-published "$version")
    fi
    commit=$(git -C "$root/site" rev-parse --short "v$version^{commit}")
    work=$(mktemp -d)
    trap 'docker rm -f "$container" >/dev/null 2>&1 || true; git -C "$root/site" worktree remove --force "$work/src" >/dev/null 2>&1 || true; rm -rf "$work"' EXIT
    git -C "$root/site" worktree add --detach "$work/src" "v$version" >/dev/null
    (cd "$work/src" && bun install --frozen-lockfile && bun run build)
    tag="$repo:v$version-$commit"
    docker buildx build --platform linux/amd64 --load -t "$tag" -t "$repo:latest" "$work/src"
    smoke "$tag" "$version"
    if [ "$push" = --push ]; then
      docker push "$tag"
      docker push "$repo:latest"
      docker buildx imagetools inspect "$repo:latest" --format '{{json .Manifest.Digest}}'
    else
      echo "Built and smoke-tested $tag. Re-run with --push to publish it and :latest."
    fi
    ;;
  *)
    echo "usage: site-image.sh preview | release VERSION [--push]" >&2
    exit 2
    ;;
esac
