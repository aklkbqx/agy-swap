#!/usr/bin/env bash
# Install the native agy-swap binary. No Python runtime is required.
set -euo pipefail

VERSION="${AGY_SWAP_VERSION:-3.3.1}"
VERSION="${VERSION#v}"
TARGET_DIR="${AGY_SWAP_TARGET_DIR:-${HOME}/.local/bin}"
TARGET_FILE="${TARGET_DIR}/agy-swap"
RELEASE_BASE="${AGY_SWAP_RELEASE_MIRROR:-https://github.com/aklkbqx/agy-swap/releases/download/v${VERSION}}"
RELEASE_BASE="${RELEASE_BASE%/}"

GREEN='\033[0;32m'; BLUE='\033[0;34m'; YELLOW='\033[1;33m'; RED='\033[0;31m'; BOLD='\033[1m'; NC='\033[0m'
if [[ ! -t 1 || -n "${NO_COLOR:-}" ]]; then GREEN=''; BLUE=''; YELLOW=''; RED=''; BOLD=''; NC=''; fi

if [[ ! "$VERSION" =~ ^[0-9]+(\.[0-9]+){2}([.-][0-9A-Za-z.-]+)?$ ]]; then
  printf "%bError: invalid release version: %s%b\n" "$RED" "$VERSION" "$NC" >&2
  exit 1
fi

if ! command -v curl >/dev/null 2>&1; then
  printf "%bError: curl is required.%b\n" "$RED" "$NC" >&2
  exit 1
fi

case "$(uname -s)" in
  Darwin) os_name="darwin" ;;
  Linux) os_name="linux" ;;
  *) printf "%bError: this installer supports macOS and Linux. On Windows run install.ps1.%b\n" "$RED" "$NC" >&2; exit 1 ;;
esac
case "$(uname -m)" in
  x86_64|amd64) arch_name="amd64" ;;
  arm64|aarch64) arch_name="arm64" ;;
  *) printf "%bError: unsupported architecture: %s%b\n" "$RED" "$(uname -m)" "$NC" >&2; exit 1 ;;
esac

# If agy-swap is managed by Homebrew (and user did not pin custom version or target dir), delegate to brew upgrade
if [[ -z "${AGY_SWAP_TARGET_DIR:-}" && -z "${AGY_SWAP_VERSION:-}" ]] && command -v brew >/dev/null 2>&1; then
  is_brew=0
  if brew list --formula 2>/dev/null | grep -qx "agy-swap"; then
    is_brew=1
  else
    existing_bin="$(command -v agy-swap 2>/dev/null || true)"
    if [[ -n "$existing_bin" ]]; then
      resolved_bin="$(readlink "$existing_bin" 2>/dev/null || true)"
      if [[ "$resolved_bin" == *"Cellar/agy-swap"* || "$existing_bin" == *"/homebrew/bin/agy-swap"* ]]; then
        is_brew=1
      fi
    fi
  fi
  if [[ "$is_brew" == "1" ]]; then
    printf "%b●%b agy-swap is managed by Homebrew. Upgrading via brew...\n" "$BLUE" "$NC"
    brew upgrade aklkbqx/agy-swap/agy-swap || brew upgrade agy-swap
    if [[ -f "${HOME}/.local/bin/agy-swap" ]]; then
      rm -f "${HOME}/.local/bin/agy-swap"
      printf "  %b✓%b Removed duplicate binary at %s to prevent shadowing Homebrew\n" "$YELLOW" "$NC" "${HOME}/.local/bin/agy-swap"
    fi
    if [[ -L "${HOME}/.local/bin/agy-statusline" ]]; then
      sl_target="$(readlink "${HOME}/.local/bin/agy-statusline" 2>/dev/null || true)"
      if [[ "$sl_target" == "agy-swap" || "$sl_target" == "${HOME}/.local/bin/agy-swap" ]]; then
        rm -f "${HOME}/.local/bin/agy-statusline"
      fi
    fi
    printf "\n%b🚀 Upgrade complete! Run '%bagy-swap%b' to launch the interactive manager.%b\n\n" "$GREEN" "$BOLD" "$GREEN" "$NC"
    exit 0
  fi
fi

# If target directory was not explicitly overridden, update where agy-swap is currently installed
if [[ -z "${AGY_SWAP_TARGET_DIR:-}" ]]; then
  existing_path="$(type -P agy-swap 2>/dev/null || command -v agy-swap 2>/dev/null || true)"
  if [[ -n "$existing_path" && "$existing_path" == */* ]]; then
    existing_dir="$(dirname "$existing_path")"
    if [[ -w "$existing_dir" ]]; then
      TARGET_DIR="$existing_dir"
      TARGET_FILE="$existing_path"
    fi
  fi
fi

asset_name="agy-swap_v${VERSION}_${os_name}_${arch_name}"
mkdir -p "$TARGET_DIR"
tmp_dir="$(mktemp -d "${TARGET_DIR}/.agy-swap-install.XXXXXX")"
trap 'rm -rf "$tmp_dir"' EXIT

find_ca_bundle() {
  if [[ -n "${AGY_SWAP_CA_BUNDLE:-}" && -f "${AGY_SWAP_CA_BUNDLE}" ]]; then
    echo "${AGY_SWAP_CA_BUNDLE}"
    return 0
  fi
  local candidates=(
    "/etc/ssl/cert.pem"
    "/etc/ssl/certs/ca-certificates.crt"
    "/etc/pki/tls/certs/ca-bundle.crt"
    "/etc/ssl/ca-bundle.pem"
    "/etc/pki/ca-trust/extracted/pem/tls-ca-bundle.pem"
  )
  for ca in "${candidates[@]}"; do
    if [[ -f "$ca" ]]; then
      echo "$ca"
      return 0
    fi
  done
  return 1
}

download_file() {
  local url="$1"
  local dest="$2"
  local opts=("-fsSL" "--proto" "=https" "--tlsv1.2")

  if [[ "${AGY_SWAP_INSECURE:-0}" == "1" ]]; then
    opts+=("-k")
  fi
  if [[ -n "${AGY_SWAP_CURL_FLAGS:-}" ]]; then
    set -f
    # shellcheck disable=SC2206
    opts+=(${AGY_SWAP_CURL_FLAGS})
    set +f
  fi

  # Attempt 1: Standard TLS verification
  if curl "${opts[@]}" "$url" -o "$dest" 2>/dev/null; then
    return 0
  fi

  # Attempt 2: Auto-detect System or Custom Root CA Bundle if standard failed
  local sys_ca
  if sys_ca="$(find_ca_bundle 2>/dev/null)"; then
    if curl "${opts[@]}" --cacert "$sys_ca" "$url" -o "$dest" 2>/dev/null; then
      return 0
    fi
  fi

  # Attempt 3: Encrypted DNS (DoH) to bypass local DNS sinkholes while keeping strict TLS
  if curl "${opts[@]}" --doh-url "${AGY_SWAP_DOH_URL:-https://1.1.1.1/dns-query}" "$url" -o "$dest" 2>/dev/null; then
    return 0
  fi

  # Attempt 4: Verbose attempt to surface error
  curl "${opts[@]}" "$url" -o "$dest"
}

printf "%b●%b Installing %bagy-swap v%s%b for %s/%s...\n" "$BLUE" "$NC" "$BOLD" "$VERSION" "$NC" "$os_name" "$arch_name"
printf "  %b↓%b Downloading release binary from GitHub...\n" "$BLUE" "$NC"

download_release_pair() {
  local base="$1"
  download_file "${base}/checksums.txt" "${tmp_dir}/checksums.txt" && \
    download_file "${base}/${asset_name}" "${tmp_dir}/${asset_name}"
}

if [[ -n "${AGY_SWAP_CA_BUNDLE:-}" && ! -f "${AGY_SWAP_CA_BUNDLE}" ]]; then
  printf "  %b!%b AGY_SWAP_CA_BUNDLE file was not found: %s\n" "$YELLOW" "$NC" "$AGY_SWAP_CA_BUNDLE" >&2
fi
if [[ "${AGY_SWAP_INSECURE:-0}" == "1" ]]; then
  printf "  %b!%b TLS certificate checks are off. The checksum comes over the same connection, so it cannot detect a tampered download.\n" "$YELLOW" "$NC" >&2
fi

download_ok=0
if [[ -n "${AGY_SWAP_RELEASE_MIRROR:-}" && "$RELEASE_BASE" != */v"${VERSION}" ]]; then
  if download_release_pair "${RELEASE_BASE}/v${VERSION}"; then
    download_ok=1
  fi
fi
if [[ "$download_ok" -eq 0 ]] && download_release_pair "${RELEASE_BASE}"; then
  download_ok=1
fi

if [[ "$download_ok" -eq 0 ]]; then
  printf "\n%bError: Failed to download release asset.%b\n" "$RED" "$NC" >&2
  printf "%bIf you are behind a corporate proxy, VPN, or firewall blocking release-assets.githubusercontent.com:%b\n" "$YELLOW" "$NC" >&2
  printf "  1) Supply your corporate Root CA bundle or a release mirror:\n" >&2
  printf "     %bAGY_SWAP_CA_BUNDLE=/path/to/ca.pem AGY_SWAP_RELEASE_MIRROR=https://... bash install.sh%b\n" "$BOLD" "$NC" >&2
  printf "  2) Or compile directly with Go (bypasses GitHub releases):\n" >&2
  printf "     %bgo install github.com/aklkbqx/agy-swap/v3/cmd/agy-swap@latest%b\n\n" "$BOLD" "$NC" >&2
  exit 1
fi

expected_sha="$(awk -v name="$asset_name" '$2 == name || $2 == "*" name { print $1; exit }' "${tmp_dir}/checksums.txt")"
if [[ ! "$expected_sha" =~ ^[a-fA-F0-9]{64}$ ]]; then
  printf "%bError: release checksum is missing or invalid.%b\n" "$RED" "$NC" >&2
  exit 1
fi

if command -v sha256sum >/dev/null 2>&1; then
  actual_sha="$(sha256sum "${tmp_dir}/${asset_name}" | awk '{print $1}')"
elif command -v shasum >/dev/null 2>&1; then
  actual_sha="$(shasum -a 256 "${tmp_dir}/${asset_name}" | awk '{print $1}')"
else
  actual_sha="$(openssl dgst -sha256 "${tmp_dir}/${asset_name}" | awk '{print $NF}')"
fi

actual_sha="$(printf '%s' "$actual_sha" | tr '[:upper:]' '[:lower:]')"
expected_sha="$(printf '%s' "$expected_sha" | tr '[:upper:]' '[:lower:]')"

if [[ "$actual_sha" != "$expected_sha" ]]; then
  printf "%bError: SHA-256 checksum verification failed; installation aborted.%b\n" "$RED" "$NC" >&2
  exit 1
fi
printf "  %b✓%b Cryptographic SHA-256 integrity verified: %b%s...%b\n" "$GREEN" "$NC" "$BOLD" "${expected_sha:0:16}" "$NC"

chmod 0755 "${tmp_dir}/${asset_name}"
reported_version="$("${tmp_dir}/${asset_name}" --version 2>/dev/null || true)"
reported_bin=""
reported_ver=""
read -r reported_bin reported_ver _ <<<"$reported_version"
if [[ "$reported_bin" != "agy-swap" || "$reported_ver" != "v${VERSION}" ]]; then
  printf "%bError: downloaded binary reported an unexpected version: %s%b\n" "$RED" "$reported_version" "$NC" >&2
  exit 1
fi
printf "  %b✓%b Binary self-test passed: %b%s%b\n" "$GREEN" "$NC" "$BOLD" "$reported_version" "$NC"

if [[ -f "$TARGET_FILE" ]]; then cp -p "$TARGET_FILE" "${TARGET_FILE}.bak"; fi
if ! mv -f "${tmp_dir}/${asset_name}" "$TARGET_FILE"; then
  [[ -f "${TARGET_FILE}.bak" ]] && mv -f "${TARGET_FILE}.bak" "$TARGET_FILE"
  printf "%bError: failed to install the binary; the previous version was restored.%b\n" "$RED" "$NC" >&2
  exit 1
fi
rm -f "${TARGET_FILE}.bak"
ln -sf "$(basename "$TARGET_FILE")" "${TARGET_DIR}/agy-statusline"

trap - EXIT
rm -rf "$tmp_dir"

"$TARGET_FILE" --sync-session >/dev/null 2>&1 || true

printf "  %b✓%b Installed binary to %b%s%b\n" "$GREEN" "$NC" "$BOLD" "$TARGET_FILE" "$NC"
printf "  %b✓%b Linked companion CLI at %b%s%b -> %s\n" "$GREEN" "$NC" "$BOLD" "${TARGET_DIR}/agy-statusline" "$NC" "$(basename "$TARGET_FILE")"
if [[ ":${PATH}:" != *":${TARGET_DIR}:"* ]]; then
  printf "\n%bNote: %s is not in your current PATH. Add this line to your shell profile (~/.zshrc or ~/.bashrc):%b\n" "$YELLOW" "$TARGET_DIR" "$NC"
  printf '  export PATH="%s:$PATH"\n' "$TARGET_DIR"
fi

printf "\n%b🚀 Installation complete! Run '%bagy-swap%b' to launch the interactive manager.%b\n\n" "$GREEN" "$BOLD" "$GREEN" "$NC"
