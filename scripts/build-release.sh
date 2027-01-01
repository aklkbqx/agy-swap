#!/bin/sh
set -eu
version=${1:?usage: build-release.sh VERSION BUILD_ID [DIST_DIR]}
build_id=${2:?build ID is required}
dist=${3:-dist/release}
if ! printf '%s\n' "$version" | LC_ALL=C grep -Eq '^(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)$'; then
  echo 'Expected a stable X.Y.Z version' >&2
  exit 2
fi
case "$build_id" in
  release|"release-v$version") ;;
  *)
    echo "Invalid release build ID '$build_id': expected 'release' or 'release-v$version'" >&2
    exit 2
    ;;
esac
if [ "$(go env GOHOSTOS)" != darwin ]; then
  echo 'Run on the macOS release builder: Darwin assets require Security.framework and cgo.' >&2
  exit 1
fi
# Signing is all or nothing. The updater only reads a raw base64 public key, and
# a binary that carries one refuses every release without a matching signature.
signing_key=${AGY_SWAP_SIGNING_KEY_FILE:-}
signing_pubkey=${AGY_SWAP_RELEASE_PUBKEY:-}
if [ -n "$signing_key$signing_pubkey" ]; then
  if [ -z "$signing_key" ] || [ -z "$signing_pubkey" ]; then
    echo 'Set both AGY_SWAP_SIGNING_KEY_FILE and AGY_SWAP_RELEASE_PUBKEY to sign, or neither' >&2
    exit 1
  fi
  if [ ! -r "$signing_key" ]; then
    echo 'AGY_SWAP_SIGNING_KEY_FILE is not readable' >&2
    exit 1
  fi
  if ! printf '%s' "$signing_pubkey" | LC_ALL=C grep -Eq '^[A-Za-z0-9+/]{43}=$'; then
    echo 'AGY_SWAP_RELEASE_PUBKEY must be a 32-byte Ed25519 public key in base64' >&2
    exit 1
  fi
else
  echo 'Release will not be signed: no signing key is configured'
fi
go run ./cmd/releasetool verify-metadata "$version" .
# Assets come only from the clean annotated tag, built by a patched toolchain.
go run ./cmd/releasetool verify-source "$version" .
go run "golang.org/x/vuln/cmd/govulncheck@${GOVULNCHECK_VERSION:-v1.9.0}" ./...
# Build beside the dedicated output directory so failures preserve its last
# validated contents and publication cannot include binaries from older runs.
case "$(basename "$dist")" in ''|.|..) echo 'Expected a dedicated output directory' >&2; exit 2;; esac
if [ -L "$dist" ]; then echo 'Output directory must not be a symlink' >&2; exit 2; fi
mkdir -p "$(dirname "$dist")"
stage=$(mktemp -d "${dist%/}.stage.XXXXXX")
cleanup() {
  if [ -d "$stage/previous" ] && [ ! -e "$dist" ]; then mv "$stage/previous" "$dist"; fi
  rm -rf "$stage"
}
trap cleanup EXIT
mkdir "$stage/assets"
ldflags="-s -w -X main.version=$version -X main.buildID=$build_id"
if [ -n "$signing_pubkey" ]; then
  ldflags="$ldflags -X github.com/aklkbqx/agy-swap/v3/internal/app.releaseSigningPubKeyB64=$signing_pubkey"
fi
for target in darwin/amd64 darwin/arm64 linux/amd64 linux/arm64 windows/amd64 windows/arm64; do
  platform=${target%/*}
  arch=${target#*/}
  suffix=
  cgo=0
  if [ "$platform" = darwin ]; then cgo=1; fi
  if [ "$platform" = windows ]; then suffix=.exe; fi
  asset="$stage/assets/agy-swap_v${version}_${platform}_${arch}${suffix}"
  if [ "$platform" = darwin ]; then
    MACOSX_DEPLOYMENT_TARGET=13.0 \
    CGO_CFLAGS="-mmacosx-version-min=13.0" \
    CGO_LDFLAGS="-mmacosx-version-min=13.0" \
    CGO_ENABLED=1 GOOS="$platform" GOARCH="$arch" go build -trimpath -ldflags "$ldflags" -o "$asset" ./cmd/agy-swap
  else
    CGO_ENABLED="$cgo" GOOS="$platform" GOARCH="$arch" go build -trimpath -ldflags "$ldflags" -o "$asset" ./cmd/agy-swap
  fi
  printf 'Built %s\n' "$asset"
done
go run ./cmd/releasetool checksums "$stage/assets"
if [ -n "$signing_key" ]; then
  go run ./cmd/releasetool sign-checksums "$stage/assets/checksums.txt" "$signing_key" "$stage/assets/checksums.txt.sig"
  go run ./cmd/releasetool verify-signature "$stage/assets/checksums.txt" "$stage/assets/checksums.txt.sig" "$signing_pubkey"
fi
go run ./cmd/releasetool verify-assets "$version" "$stage/assets"
go run ./cmd/releasetool verify-builds "$version" "$stage/assets" .
go run ./cmd/releasetool verify-version "$version" install.sh
go run ./cmd/releasetool verify-version "$version" install.ps1
# Generates the local formula only. Publishing the tap is a separate opt-in step.
./scripts/update-homebrew-tap.sh "$version" "$stage/assets"
reported_version=$("$stage/assets/agy-swap_v${version}_darwin_$(go env GOHOSTARCH)" --version)
printf '%s\n' "$reported_version"
if [ "$reported_version" != "agy-swap v${version}" ]; then
  echo "Release binary reported unexpected version '$reported_version': expected 'agy-swap v${version}'" >&2
  exit 1
fi
if [ -e "$dist" ]; then mv "$dist" "$stage/previous"; fi
mv "$stage/assets" "$dist"
mv "$stage/assets.rb" "${dist%/}.rb"
printf 'Validated release assets: %s\n' "$dist"
