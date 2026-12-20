#!/bin/sh
set -eu

REPO="wilbeibi/rex-daytona"
PREFIX="${PREFIX:-$HOME/.local}"
BINDIR="${PREFIX}/bin"
VERSION="${REX_DAYTONA_VERSION:-latest}"

uname_s=$(uname -s)
case "$uname_s" in
  Darwin) OS="darwin" ;;
  Linux)  OS="linux" ;;
  *)
    echo "error: unsupported OS: $uname_s (macOS and Linux only)" >&2
    exit 1
    ;;
esac

uname_m=$(uname -m)
case "$uname_m" in
  arm64|aarch64) ARCH="arm64" ;;
  x86_64|amd64)  ARCH="amd64" ;;
  *)
    echo "error: unsupported architecture: $uname_m" >&2
    exit 1
    ;;
esac

ARCHIVE="rex-daytona_${OS}_${ARCH}.tar.gz"
if [ -n "${REX_DAYTONA_BASE_URL:-}" ]; then
  BASE_URL="${REX_DAYTONA_BASE_URL%/}"
elif [ "$VERSION" = "latest" ]; then
  BASE_URL="https://github.com/${REPO}/releases/latest/download"
else
  BASE_URL="https://github.com/${REPO}/releases/download/${VERSION}"
fi

TMPDIR=$(mktemp -d)
trap 'rm -rf "$TMPDIR"' EXIT INT TERM

echo "Downloading ${ARCHIVE}..." >&2
curl -fsSL "${BASE_URL}/${ARCHIVE}" -o "${TMPDIR}/${ARCHIVE}"
curl -fsSL "${BASE_URL}/checksums.txt" -o "${TMPDIR}/checksums.txt"

expected=$(awk -v f="$ARCHIVE" '$2 == f || $2 == "*" f { print $1; exit }' "${TMPDIR}/checksums.txt")
if [ -z "$expected" ]; then
  echo "error: ${ARCHIVE} not found in checksums.txt" >&2
  exit 1
fi

if command -v shasum >/dev/null 2>&1; then
  actual=$(shasum -a 256 "${TMPDIR}/${ARCHIVE}" | awk '{print $1}')
elif command -v sha256sum >/dev/null 2>&1; then
  actual=$(sha256sum "${TMPDIR}/${ARCHIVE}" | awk '{print $1}')
else
  echo "error: neither shasum nor sha256sum found" >&2
  exit 1
fi

if [ "$actual" != "$expected" ]; then
  echo "error: checksum mismatch for ${ARCHIVE}" >&2
  echo "  expected: $expected" >&2
  echo "  actual:   $actual" >&2
  exit 1
fi

tar -xzf "${TMPDIR}/${ARCHIVE}" -C "$TMPDIR" rex-daytona
install -d "$BINDIR"
install -m 0755 "${TMPDIR}/rex-daytona" "${BINDIR}/rex-daytona"

echo "Installed $("${BINDIR}/rex-daytona" version) to ${BINDIR}/rex-daytona" >&2

# `rbox` is the everyday name: a symlink, never written over a file that is not ours.
link="${BINDIR}/rbox"
if [ -L "$link" ] && [ "$(readlink "$link")" = "rex-daytona" ]; then
  :
elif [ -e "$link" ] || [ -L "$link" ]; then
  echo "Left ${link} alone because another program owns it; use rex-daytona, or: alias rbox=rex-daytona" >&2
else
  ln -s rex-daytona "$link"
  echo "Linked ${link} -> rex-daytona" >&2
fi

case ":${PATH}:" in
  *":${BINDIR}:"*)
    found=$(command -v rbox 2>/dev/null || true)
    if [ -n "$found" ] && [ "$found" != "$link" ]; then
      echo "Note: ${found} comes before ${link} on your PATH, so 'rbox' runs that program" >&2
    fi
    echo "Start with: rbox new" >&2
    ;;
  *) echo "Add ${BINDIR} to your PATH, then run: rbox new" >&2 ;;
esac
