#!/usr/bin/env bash
# Record the showcase clips in scripts/tapes/ with the demo binary and
# fictional @example.invalid accounts. No real credentials are read.
set -euo pipefail

ROOT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
cd "$ROOT_DIR"

for tool in vhs ttyd ffmpeg go; do
  if ! command -v "$tool" >/dev/null 2>&1; then
    echo "error: '$tool' is not installed (brew install vhs installs ttyd and ffmpeg)." >&2
    exit 1
  fi
done

VERSION="${VERSION:-$(sed -n 's/^VERSION ?= //p' Makefile)}"
if [ -z "$VERSION" ]; then
  echo "error: VERSION is not set and could not be read from Makefile." >&2
  exit 1
fi

WORK_DIR="$(mktemp -d "${TMPDIR:-/tmp}/agy-media-XXXXXX")"
# Commands such as `doctor` print the demo home. A short, fixed link keeps the
# recording machine's temp folders and user name out of the published clips.
DEMO_LINK="/tmp/agy-swap-demo"
if [ -e "$DEMO_LINK" ] && [ ! -L "$DEMO_LINK" ]; then
  echo "error: $DEMO_LINK exists and is not a symlink; remove it before recording." >&2
  exit 1
fi
trap 'rm -rf "$WORK_DIR"; [ -L "$DEMO_LINK" ] && rm -f "$DEMO_LINK"' EXIT
BIN_DIR="$WORK_DIR/bin"
LOG="$WORK_DIR/invocations.log"
mkdir -p "$BIN_DIR" "$WORK_DIR/home" "$WORK_DIR/docs/assets" "$WORK_DIR/dist/media" "$WORK_DIR/site/public/media"
# VHS writes relative Output paths into staging; published assets are untouched
# until every tape, invocation and poster has succeeded.

echo "==> Building demo binary (v${VERSION})..."
go build -trimpath -ldflags "-s -w -X main.version=${VERSION}" -o "$BIN_DIR/agy-swap-demo" ./cmd/agy-swap-demo

# NewDemo seeds accounts.json and refuses to overwrite an existing one, so
# every call gets a fresh demo home. The log proves the tapes ran this
# wrapper and not an agy-swap installed elsewhere on PATH. The demo sees only
# system folders on PATH, so it never reports binaries from the owner's home.
cat >"$BIN_DIR/agy-swap" <<EOF
#!/usr/bin/env bash
demo_home="\$(mktemp -d "$WORK_DIR/home/run-XXXXXX")"
ln -sfn "\$demo_home" "$DEMO_LINK"
status=0
HOME="$DEMO_LINK" PATH="$BIN_DIR:/usr/bin:/bin:/usr/sbin:/sbin" \\
  env -u AGY_SWAP_AGY_BIN "$BIN_DIR/agy-swap-demo" "\$@" || status=\$?
echo "\$status \$*" >>"$LOG"
exit "\$status"
EOF
chmod +x "$BIN_DIR/agy-swap"

export PATH="$BIN_DIR:$PATH"
export HOME="$WORK_DIR/home"
export TERM="xterm-256color"
# Record the product palette regardless of the invoking shell's output policy.
unset NO_COLOR
export COLORTERM="truecolor"
# Reset times in the clips should not reveal the recording machine's time zone.
export TZ="UTC"

# Poster frame (seconds into the MP4) for each clip; empty means the last frame.
poster_at() {
  case "$1" in
    switch) echo 1.0 ;;
    dashboard) echo 9.5 ;;
    runtime) echo 6.4 ;;
    cli) echo "" ;;
    profiles) echo "" ;;
    doctor) echo "" ;;
    *) echo "" ;;
  esac
}

optimize_mp4() {
  local src="$1" dst="$2"
  ffmpeg -v error -y -i "$src" -c:v libx264 -preset medium -crf 18 -pix_fmt yuv420p -movflags +faststart "$dst"
}

encode_gif() {
  local src="$1" dst="$2" palette="$3"
  ffmpeg -v error -y -i "$src" -vf "fps=20,scale=1200:-1:flags=lanczos,palettegen=stats_mode=diff" "$palette"
  ffmpeg -v error -y -i "$src" -i "$palette" -lavfi "fps=20,scale=1200:-1:flags=lanczos[x];[x][1:v]paletteuse=dither=sierra2_4a:diff_mode=rectangle" "$dst"
}

ONLY_TAPE="${1:-}"

cd "$WORK_DIR"
for tape in "$ROOT_DIR"/scripts/tapes/*.tape; do
  name="$(basename "$tape" .tape)"
  if [ -n "$ONLY_TAPE" ] && [ "$name" != "$ONLY_TAPE" ]; then
    continue
  fi
  echo "==> Recording $name..."
  : >"$LOG"
  vhs "$tape"
  if [ ! -s "$LOG" ]; then
    echo "error: $name did not run the demo wrapper; refusing to publish the clip." >&2
    rm -f "docs/assets/$name.gif" "docs/assets/$name.mp4"
    exit 1
  fi
  if grep -qv '^0 ' "$LOG"; then
    echo "error: $name had a failing demo command:" >&2
    cat "$LOG" >&2
    exit 1
  fi

  src_mp4="docs/assets/$name.mp4"
  optimize_mp4 "$src_mp4" "dist/media/$name.mp4"
  encode_gif "dist/media/$name.mp4" "docs/assets/$name.gif" "$WORK_DIR/${name}-palette.png"

  at="$(poster_at "$name")"
  seek=(-sseof -0.2)
  [ -z "$at" ] || seek=(-ss "$at")
  # A 256-colour palette keeps terminal text sharp at a third of the size.
  ffmpeg -v error -y "${seek[@]}" -i "dist/media/$name.mp4" -frames:v 1 \
    -vf "split[a][b];[a]palettegen[p];[b][p]paletteuse=dither=none" "site/public/media/$name.png"
  cp -f "dist/media/$name.mp4" "site/public/media/$name.mp4"
done

promo_tape="$ROOT_DIR/scripts/promo/showcase-16x9.tape"
if [ -z "$ONLY_TAPE" ] && [ -f "$promo_tape" ]; then
  echo "==> Recording promo showcase-16x9..."
  : >"$LOG"
  vhs "$promo_tape"
  if [ ! -s "$LOG" ] || grep -qv '^0 ' "$LOG"; then
    echo "error: showcase-16x9 had a missing or failing demo command:" >&2
    cat "$LOG" >&2 || true
    exit 1
  fi
  optimize_mp4 "dist/media/showcase-16x9.mp4" "dist/media/showcase-16x9.faststart.mp4"
  mv -f "dist/media/showcase-16x9.faststart.mp4" "dist/media/showcase-16x9.mp4"
fi

# README GIFs and Site runtime assets are versioned; local MP4 copies are not.
mkdir -p "$ROOT_DIR/docs/assets" "$ROOT_DIR/site/public/media" "$ROOT_DIR/dist/media"
cp -f docs/assets/*.gif "$ROOT_DIR/docs/assets/"
cp -f dist/media/*.mp4 "$ROOT_DIR/dist/media/"
cp -f site/public/media/*.png site/public/media/*.mp4 "$ROOT_DIR/site/public/media/"
# Local launch kit (ignored by Git) reuses the switch clip and 16:9 reel.
if [ -z "$ONLY_TAPE" ] && [ -d "$ROOT_DIR/promo" ]; then
  cp -f docs/assets/switch.gif "$ROOT_DIR/promo/agy-swap-demo.gif"
  cp -f dist/media/switch.mp4 "$ROOT_DIR/promo/agy-swap-demo.mp4"
  if [ -f "dist/media/showcase-16x9.mp4" ]; then
    cp -f "dist/media/showcase-16x9.mp4" "$ROOT_DIR/promo/agy-swap-showcase-16x9.mp4"
  fi
fi

echo "==> Recorded:"
ls -lh "$ROOT_DIR"/docs/assets/*.gif "$ROOT_DIR"/dist/media/*.mp4 "$ROOT_DIR"/site/public/media/*
