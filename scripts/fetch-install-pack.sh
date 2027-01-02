#!/usr/bin/env bash
#
# fetch-install-pack.sh - download the versioned Naslos install pack published
# by the Naslos-Linux release CI, verify its sha256, and extract it into
# ./installpack/ (which is go:embed-ed and gitignored).
#
# The pack is produced by `make install-pack` in AessemOps/Naslos-Linux and
# attached to a `v<version>` GitHub release:
#   naslos-install-pack-<version>.tar.gz
#   naslos-install-pack-<version>.tar.gz.sha256
#
# Environment:
#   PACK_VERSION   release version (e.g. 0.1.0). When empty, the newest
#                  vX.Y.Z tag on PACK_REPO is resolved and used.
#   PACK_TAG       the release tag to download from (default: v<PACK_VERSION>)
#   PACK_REPO      owner/repo that publishes the pack (default AessemOps/Naslos-Linux)
#   PACK_REPO_URL  git URL used to resolve the newest tag (default the HTTPS URL)
#   PACK_BASE_URL  override the download base (default GitHub releases)
#   PACK_SHA256    optional; expected tarball sha256 (also accepted as $1)
#   PACK_PUBKEY    optional; base64 or hex 32-byte raw Ed25519 public key used
#                  to verify <pack>.tar.gz.sig (fail closed when set or when
#                  the release publishes a .sig alongside the pack)
#
# Usage: scripts/fetch-install-pack.sh                 # newest vX.Y.Z tag
#        PACK_VERSION=0.1.0 scripts/fetch-install-pack.sh [sha256]
set -euo pipefail

root=$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)
PACK_VERSION="${PACK_VERSION:-}"
PACK_TAG="${PACK_TAG:-}"
PACK_REPO="${PACK_REPO:-AessemOps/Naslos-Linux}"
PACK_REPO_URL="${PACK_REPO_URL:-https://github.com/${PACK_REPO}.git}"
PACK_SHA256="${PACK_SHA256:-${1:-}}"
PACK_PUBKEY="${PACK_PUBKEY:-}"

# resolve_latest_tag prints the highest vX.Y.Z tag on PACK_REPO. Only strict
# semantic tags are considered, so a moving `latest` tag can never be picked.
resolve_latest_tag() {
    command -v git >/dev/null 2>&1 || { echo "fetch-install-pack: git is required to resolve the latest tag" >&2; return 1; }
    git ls-remote --tags --refs --sort=-v:refname "$PACK_REPO_URL" 'v*' 2>/dev/null \
        | awk '{print $2}' \
        | sed 's#^refs/tags/##' \
        | grep -E '^v[0-9]+\.[0-9]+\.[0-9]+$' \
        | head -n1
}

if [ -z "$PACK_VERSION" ]; then
    if [ -z "$PACK_TAG" ]; then
        PACK_TAG="$(resolve_latest_tag || true)"
    fi
    if [ -z "$PACK_TAG" ]; then
        # Exit 3 is the only "nothing published yet" signal. CI used to treat
        # every failure (including a checksum mismatch) as "skip", which made
        # tampering green.
        echo "fetch-install-pack: no vX.Y.Z tag found in ${PACK_REPO}; set PACK_VERSION or PACK_TAG" >&2
        exit 3
    fi
    PACK_VERSION="${PACK_TAG#v}"
fi
# An explicit PACK_VERSION without a tag means the conventional v<version> tag.
if [ -z "$PACK_TAG" ]; then
    PACK_TAG="v${PACK_VERSION}"
fi

name="naslos-install-pack-${PACK_VERSION}.tar.gz"
base="${PACK_BASE_URL:-https://github.com/${PACK_REPO}/releases/download/${PACK_TAG}}"
url="${base}/${name}"

for tool in curl tar; do
    command -v "$tool" >/dev/null 2>&1 || { echo "fetch-install-pack: missing '$tool'" >&2; exit 1; }
done

# sha256sum is GNU coreutils; macOS ships `shasum -a 256` instead.
if command -v sha256sum >/dev/null 2>&1; then
    sha256() { sha256sum "$1" | awk '{print $1}'; }
elif command -v shasum >/dev/null 2>&1; then
    sha256() { shasum -a 256 "$1" | awk '{print $1}'; }
else
    echo "fetch-install-pack: neither sha256sum nor shasum is available" >&2
    exit 1
fi

tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT

echo "fetch-install-pack: downloading ${url}"
curl -fsSL -o "$tmp/$name" "$url"

# Prefer a caller-supplied checksum; otherwise fetch the published .sha256.
if [ -z "$PACK_SHA256" ]; then
    if curl -fsSL -o "$tmp/$name.sha256" "${url}.sha256" 2>/dev/null; then
        PACK_SHA256=$(awk '{print $1; exit}' "$tmp/$name.sha256")
    else
        echo "fetch-install-pack: no .sha256 published and PACK_SHA256 unset; refusing an unverified pack" >&2
        exit 1
    fi
fi

actual=$(sha256 "$tmp/$name")
if [ "$actual" != "$PACK_SHA256" ]; then
    echo "fetch-install-pack: checksum mismatch for $name" >&2
    echo "  expected: $PACK_SHA256" >&2
    echo "  actual:   $actual" >&2
    exit 1
fi
echo "fetch-install-pack: sha256 verified ($actual)"

# Detached Ed25519 signature verification (fail closed):
# - When PACK_PUBKEY is set, <name>.sig MUST exist and verify over the exact
#   .tar.gz bytes using `openssl pkeyutl -verify -rawin`.
# - When PACK_PUBKEY is unset, probe <name>.sig: if the release publishes a
#   signature, refuse to continue unverified.
sig_present=0
if curl -fsSL -o "$tmp/$name.sig" "${url}.sig" 2>/dev/null; then
    sig_present=1
fi

if [ -n "$PACK_PUBKEY" ]; then
    if [ "$sig_present" -ne 1 ]; then
        echo "fetch-install-pack: PACK_PUBKEY is set but ${url}.sig could not be downloaded; refusing unverified pack" >&2
        exit 1
    fi
    command -v openssl >/dev/null 2>&1 || { echo "fetch-install-pack: openssl is required to verify ${name}.sig" >&2; exit 1; }
    command -v python3 >/dev/null 2>&1 || { echo "fetch-install-pack: python3 is required to decode Ed25519 key/signature material" >&2; exit 1; }
    python3 - "$PACK_PUBKEY" "$tmp/$name.sig" "$tmp/pub.der" "$tmp/sig.bin" <<'PY'
import base64
import sys

def decode_material(text: str, expected: int, label: str) -> bytes:
    cleaned = text.strip()
    if not cleaned:
        raise SystemExit(f"fetch-install-pack: {label} is empty")
    try:
        raw = base64.b64decode(cleaned, validate=True)
        if len(raw) == expected:
            return raw
    except Exception:
        pass
    try:
        raw = bytes.fromhex(cleaned)
        if len(raw) == expected:
            return raw
    except Exception:
        pass
    raise SystemExit(f"fetch-install-pack: {label} must be {expected}-byte raw base64 or hex")

pub_raw = decode_material(sys.argv[1], 32, "PACK_PUBKEY")
sig_text = open(sys.argv[2], "r", encoding="utf-8").read()
sig_raw = decode_material(sig_text, 64, "pack signature")
# ASN.1 DER SubjectPublicKeyInfo header for raw 32-byte Ed25519 public key.
ed25519_spki_prefix = bytes.fromhex("302a300506032b6570032100")
open(sys.argv[3], "wb").write(ed25519_spki_prefix + pub_raw)
open(sys.argv[4], "wb").write(sig_raw)
PY
    if ! openssl pkeyutl -verify -pubin -inkey "$tmp/pub.der" -keyform DER -rawin -in "$tmp/$name" -sigfile "$tmp/sig.bin" >/dev/null 2>&1; then
        echo "fetch-install-pack: Ed25519 signature verification failed for $name" >&2
        exit 1
    fi
    echo "fetch-install-pack: Ed25519 signature verified"
elif [ "$sig_present" -eq 1 ]; then
    echo "fetch-install-pack: ${url}.sig is published but PACK_PUBKEY is unset; refusing unverified signature" >&2
    exit 1
fi

# Replace the embedded pack contents, keeping the tracked placeholder + embed.go.
dest="$root/installpack"
mkdir -p "$dest"
find "$dest" -mindepth 1 -maxdepth 1 \
    ! -name README.md ! -name embed.go -exec rm -rf {} +
tar -xzf "$tmp/$name" -C "$dest" --strip-components=1

[ -f "$dest/metadata.json" ] || { echo "fetch-install-pack: extracted pack has no metadata.json" >&2; exit 1; }
echo "fetch-install-pack: extracted pack ${PACK_VERSION} (${PACK_TAG}) into $dest"
