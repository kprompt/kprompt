#!/usr/bin/env bash
# Install kprompt from GitHub Releases.
# Usage:
#   curl -fsSL https://kprompt.ai/install | bash
#   curl -fsSL https://cdn.jsdelivr.net/gh/kprompt/kprompt@main/install/install.sh | bash
#
# Optional:
#   KPROMPT_VERSION=v0.9.0
#   KPROMPT_INSTALL_DIR=/usr/local/bin   # system-wide (often needs: sudo bash)
set -euo pipefail

REPO="kprompt/kprompt"
BIN="kprompt"
# Default to a user-writable path (macOS /usr/local/bin is often root-owned).
PREFIX="${KPROMPT_INSTALL_DIR:-${HOME}/.local/bin}"

os="$(uname -s | tr '[:upper:]' '[:lower:]')"
arch="$(uname -m)"
case "$arch" in
  x86_64|amd64) arch="amd64" ;;
  aarch64|arm64) arch="arm64" ;;
  *) echo "unsupported arch: $arch" >&2; exit 1 ;;
esac
case "$os" in
  linux|darwin) ;;
  *) echo "unsupported os: $os" >&2; exit 1 ;;
esac

if [[ -n "${KPROMPT_VERSION:-}" ]]; then
  tag="$KPROMPT_VERSION"
else
  tag="$(curl -fsSL --proto '=https' --tlsv1.2 "https://api.github.com/repos/${REPO}/releases/latest" | sed -n 's/.*"tag_name": *"\([^"]*\)".*/\1/p' | head -1 || true)"
fi

if [[ -z "$tag" ]]; then
  echo "No GitHub release found yet. Build from source:" >&2
  echo "  go install github.com/kprompt/kprompt/cmd/kprompt@latest" >&2
  exit 1
fi

ver="${tag#v}"
asset="${BIN}_${ver}_${os}_${arch}.tar.gz"
url="https://github.com/${REPO}/releases/download/${tag}/${asset}"
tmp="$(mktemp -d)"
trap 'rm -rf "$tmp"' EXIT

echo "Downloading ${url}"
if ! curl -fL --proto '=https' --tlsv1.2 "$url" -o "${tmp}/${asset}"; then
  echo "Failed to download ${url}" >&2
  echo "Check releases: https://github.com/${REPO}/releases" >&2
  exit 1
fi

sums_url="https://github.com/${REPO}/releases/download/${tag}/checksums.txt"
if ! curl -fsSL --proto '=https' --tlsv1.2 "$sums_url" -o "${tmp}/checksums.txt"; then
  echo "Failed to download ${sums_url} — refusing to install an unverified binary." >&2
  exit 1
fi
want="$(awk -v a="$asset" '$2 == a || $2 == "*"a {print $1}' "${tmp}/checksums.txt" | head -1)"
if [[ -z "$want" ]]; then
  echo "No checksum for ${asset} in checksums.txt — refusing to install." >&2
  exit 1
fi
if command -v sha256sum >/dev/null 2>&1; then
  got="$(sha256sum "${tmp}/${asset}" | awk '{print $1}')"
else
  got="$(shasum -a 256 "${tmp}/${asset}" | awk '{print $1}')"
fi
if [[ "$got" != "$want" ]]; then
  echo "Checksum mismatch for ${asset}" >&2
  echo "  expected ${want}" >&2
  echo "  got      ${got}" >&2
  exit 1
fi
echo "Verified sha256 ${got}"

tar -xzf "${tmp}/${asset}" -C "$tmp"
bin_path="$(find "$tmp" -type f -name "$BIN" | head -1)"
if [[ -z "$bin_path" ]]; then
  echo "binary $BIN not found in archive" >&2
  exit 1
fi

mkdir -p "$PREFIX"
if [[ ! -w "$PREFIX" ]]; then
  echo "Cannot write to ${PREFIX} (permission denied)." >&2
  echo "Retry with:" >&2
  echo "  KPROMPT_INSTALL_DIR=\"\$HOME/.local/bin\" curl -fsSL https://kprompt.ai/install | bash" >&2
  echo "Or system-wide:" >&2
  echo "  curl -fsSL https://kprompt.ai/install | sudo bash" >&2
  exit 1
fi

install -m 755 "$bin_path" "${PREFIX}/${BIN}"
echo "Installed ${PREFIX}/${BIN} (${tag})"

case ":${PATH}:" in
  *":${PREFIX}:"*) ;;
  *)
    echo "Note: ${PREFIX} is not on your PATH." >&2
    echo "Add this to your shell profile (~/.zshrc):" >&2
    echo "  export PATH=\"${PREFIX}:\$PATH\"" >&2
    ;;
esac

"${PREFIX}/${BIN}" version
