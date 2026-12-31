#!/usr/bin/env bash
# Tauri's CLI rejects a bundle when the npm @tauri-apps/api or CLI minor
# differs from the Rust tauri crate minor (e.g. tauri 2.12.7 vs api 2.13.0).
# The release bundle build only runs on a tag/dispatch, so catch this drift in
# CI and in the release prepare job before spending time on bundles.
set -euo pipefail
cd "$(dirname "$0")/.."
python3 - <<'PY'
import json
import re
import sys

lock = json.load(open("desktop/package-lock.json", encoding="utf-8"))
packages = lock.get("packages", {})
api = packages.get("node_modules/@tauri-apps/api", {}).get("version")
cli = packages.get("node_modules/@tauri-apps/cli", {}).get("version")
cargo = open("desktop/src-tauri/Cargo.lock", encoding="utf-8").read()
m = re.search(r'\[\[package\]\]\nname = "tauri"\nversion = "([^"]+)"', cargo)
rust = m.group(1) if m else None


def minor(version):
    if not version:
        return None
    parts = version.split(".")
    return ".".join(parts[:2]) if len(parts) >= 2 else version


def check(label, version):
    if not version:
        raise SystemExit(f"check-tauri-versions: cannot find {label} version")
    print(f"check-tauri-versions: {label}={version}")


def check_pair(label, version):
    check(label, version)
    if minor(version) != minor(rust):
        raise SystemExit(
            f"check-tauri-versions: {label} {version} must share the tauri "
            f"crate minor {minor(rust)} (Rust tauri {rust}); bump the cargo and "
            "npm Tauri packages together"
        )


check("Rust tauri", rust)
check_pair("@tauri-apps/api", api)
check_pair("@tauri-apps/cli", cli)
print(f"check-tauri-versions: Tauri packages are aligned on {minor(rust)}")
PY
