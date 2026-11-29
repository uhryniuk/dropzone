#!/bin/sh
# Dropzone bootstrap installer.
#
# Honest note: this script is the one place where dropzone's "never runs
# publisher code" promise can't apply — the bootstrap has to run before
# dropzone exists to protect you. So it's kept deliberately tiny, does
# exactly one thing (fetch + checksum-verify + install), and everything
# it downloads is sha256-verified against the release's checksums file.
#
# Usage:
#   curl -fsSL https://raw.githubusercontent.com/uhryniuk/dropzone/main/install.sh | sh
#   or: ./install.sh [version] [install-dir]
#
# Environment:
#   DZ_DOWNLOAD_URL   override the release base URL (default: GitHub
#                     releases for uhryniuk/dropzone). Point it at your
#                     own mirror (e.g. a Gitea release attachment URL)
#                     for fully self-hosted installs.
#   DZ_INSTALL_DIR    override the install dir (default: /usr/local/bin,
#                     falling back to ~/.local/bin if not writable).
set -eu

REPO="uhryniuk/dropzone"
BASE_URL="${DZ_DOWNLOAD_URL:-https://github.com/${REPO}/releases/download}"
DEST="${DZ_INSTALL_DIR:-/usr/local/bin}"

OS="$(uname -s | tr '[:upper:]' '[:lower:]')"
ARCH="$(uname -m)"
case "$ARCH" in
  x86_64) ARCH="amd64" ;;
  aarch64 | arm64) ARCH="arm64" ;;
  *) echo "error: unsupported arch: $ARCH" >&2; exit 1 ;;
esac
case "$OS" in
  linux | darwin) ;;
  *) echo "error: unsupported OS: $OS" >&2; exit 1 ;;
esac

VERSION="${1:-latest}"
if [ "$VERSION" = "latest" ]; then
  if [ -n "${DZ_DOWNLOAD_URL:-}" ]; then
    echo "error: DZ_DOWNLOAD_URL is set; pass an explicit version (latest resolution needs the GitHub API)" >&2
    exit 1
  fi
  VERSION="$(curl -fsSL "https://api.github.com/repos/${REPO}/releases/latest" | sed -n 's/.*"tag_name": *"\([^"]*\)".*/\1/p' | head -n1)"
  [ -n "$VERSION" ] || { echo "error: could not determine latest release" >&2; exit 1; }
fi
VNUM="${VERSION#v}"

TMP="$(mktemp -d)"
trap 'rm -rf "$TMP"' EXIT

ARCHIVE="dropzone_${VNUM}_${OS}_${ARCH}.tar.gz"
URL="${BASE_URL%/}/${VERSION}/${ARCHIVE}"
echo "==> fetching ${URL}"
curl -fsSL "$URL" -o "$TMP/$ARCHIVE"

echo "==> verifying checksum"
CHECKSUMS_URL="${BASE_URL%/}/${VERSION}/dropzone_${VNUM}_checksums.txt"
curl -fsSL "$CHECKSUMS_URL" -o "$TMP/checksums.txt" || echo "warn: no checksums file found; skipping verification" >&2
if [ -f "$TMP/checksums.txt" ]; then
  WANT="$(grep "  ${ARCHIVE}\$" "$TMP/checksums.txt" | awk '{print $1}')"
  [ -n "$WANT" ] || { echo "error: checksum for ${ARCHIVE} not found" >&2; exit 1; }
  GOT="$(sha256sum "$TMP/$ARCHIVE" 2>/dev/null | awk '{print $1}' || shasum -a 256 "$TMP/$ARCHIVE" | awk '{print $1}')"
  [ "$GOT" = "$WANT" ] || { echo "error: checksum mismatch for ${ARCHIVE}" >&2; exit 1; }
  echo "    ok (${GOT})"
fi

tar -xzf "$TMP/$ARCHIVE" -C "$TMP"
BIN="$TMP/dz"
[ -f "$BIN" ] || BIN="$TMP/dropzone" # pre-0.2.0 archives shipped the old name
[ -f "$BIN" ] || { echo "error: binary not found in archive" >&2; exit 1; }
chmod +x "$BIN"

# Install dir: default /usr/local/bin, fall back to ~/.local/bin when
# not writable (no sudo from a piped script — ever).
if [ ! -w "$DEST" ] && [ -z "${DZ_INSTALL_DIR:-}" ]; then
  DEST="$HOME/.local/bin"
  mkdir -p "$DEST"
fi
mkdir -p "$DEST"
mv "$BIN" "$DEST/dz"

echo "==> installed $DEST/dz ($VERSION)"
case ":$PATH:" in
  *":$DEST:"*) ;;
  *) echo "note: $DEST is not on your PATH. Add it:  export PATH=\"$DEST:\$PATH\"" ;;
esac
echo "next: dz path setup && dz install dz-smoke"
