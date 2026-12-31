# AI Handoff — Naslos Installer

Session-to-session state for `AessemOps/Naslos-Installer`. Companion repo:
`AessemOps/Naslos-Linux` (publishes the install pack). Contract:
[`Naslos-Linux/docs/installer-contract.md`](https://github.com/AessemOps/Naslos-Linux/blob/master/docs/installer-contract.md).
Plan: [`.kilo/plans/desktop-installer-app.md`](.kilo/plans/desktop-installer-app.md).
Spec: `Naslos-Linux/docs/spec.md` §FR-INSTALL.

## Released — 0.3.0

`naslos-v0.3.0` was published from the Naslos-Linux `v0.3.0` pack. It consumes
the pack's additive `kubernetesVersion` (passed explicitly to
`generate.NewInput`; older packs fall back to the machinery default), re-runs
Helm on `--resume` when the deployed chart is older than the pack (with
`ResetValues`), and requires the admin password only while the `admin` step is
pending.

## Released — 0.3.3

`naslos-v0.3.3` is published from the Naslos-Linux `v0.3.3` pack. It includes
the NIC detection fix (`{{INTERFACE}}`, the 0.3.0 install blocker), the desktop
Retry `--resume` fix, and the engine/UI version 0.3.3 parity. The engine
detects the link carrying the node IP from maintenance-mode Talos resources;
the VM resolves to `eth0`, hardware to `ens3`/`enp…`.

The 0.3.3 API image is deployed on the node; the web updater now offers the
full 0.3.3 release. The updater null-release and pack-root fixes are included.

## Released — 0.3.4

`naslos-v0.3.4` was published by the `Naslos-Linux v0.3.4` release dispatch,
from the `v0.3.4` pack. The engine, desktop app and Tauri shell are at 0.3.4
(version parity). The pack carries the upgrader ConfigMap `data` write and the
`TALOS_NODES` fix; the node completed the 0.3.1 → 0.3.4 web upgrade.

## Released — 0.3.5

`naslos-v0.3.5` was published by the `Naslos-Linux v0.3.5` release dispatch,
from the `v0.3.5` pack. The engine, desktop app and Tauri shell are at 0.3.5
(version parity). The pack carries the official catalog source tracking
`NaslosCharts` `main` instead of a fixed commit, so catalog refreshes see new
charts. The macOS bundle was rerun once after a runner cancellation; all
platform assets are attached.

## Released — 0.3.6

`naslos-v0.3.6` was published by the `Naslos-Linux v0.3.6` release dispatch,
from the `v0.3.6` pack. The engine, desktop app and Tauri shell are at 0.3.6
(version parity). The pack carries catalog chart icons (the API exposes the
`Chart.yaml` `icon` URL and the UI renders it). The macOS bundle was rerun once
after a runner cancellation; all platform assets are attached.

## Released — 0.3.7

`naslos-v0.3.7` was published by the `Naslos-Linux v0.3.7` release dispatch,
from the `v0.3.7` pack (Talos **v1.14.5**). The engine, desktop app and Tauri
shell are at 0.3.7 (version parity). The pack carries the UI node-reboot action
and the ZFS dataset/disk safety fixes; the node is on Talos v1.14.5.

## Released — 0.3.8

`naslos-v0.3.8` was published by the `Naslos-Linux v0.3.8` release dispatch,
from the `v0.3.8` pack (Talos **v1.14.5**). The engine, desktop app and Tauri
shell are at 0.3.8. The pack adds pool-backed app persistence plus the ZFS
disk/share permission fixes; the operator updates the instance from the
Naslos web UI.

## macOS signing (2026-12-31)

`naslos-v0.9.0` macOS assets were published unsigned: `tauri.conf.json` had no
`signingIdentity` (Tauri skips signing when it is unset), so the `.app` bundle
had no `_CodeSignature` and Gatekeeper reported it as damaged on download.
`desktop/src-tauri/tauri.macos.conf.json` now sets `signingIdentity: "-"`
(ad-hoc signing) so the bundle is valid on Apple Silicon and users get the
standard "Open Anyway" flow instead of "damaged". The release job also
supports Developer ID signing + notarization when these repository secrets are
configured: `APPLE_CERTIFICATE`, `APPLE_CERTIFICATE_PASSWORD`,
`APPLE_SIGNING_IDENTITY`, `APPLE_ID`, `APPLE_PASSWORD`, `APPLE_TEAM_ID` (all
six or none; Tauri imports the `.p12` and notarizes — see the Tauri macOS
signing guide). The publish job restores executable bits on the `.app` before
creating `.app.tar.gz`, because `actions/upload-artifact` drops file modes.
The next release picks all of this up; mention the first-launch steps in the
release notes (now generated automatically).

## What this is

The desktop installer (Tauri v2 shell + Svelte wizard) plus the headless Go
engine `naslos-install` that provisions the Naslos node from a machine booted
from the Talos ISO (the Naslos ZFS schematic). The engine is a standalone binary
so it runs headless and bundles as a Tauri sidecar. Nothing here touches a node
without the user's inputs.

## Repo state (2026-09-27)

- `main` @ `f9fb079` (first commit — repo bootstrap).
- **Open PR [#1](https://github.com/AessemOps/Naslos-Installer/pull/1)**,
  branch `feat/engine-talos-config` (`main`..`823267e`):
  - `35287b4` `feat(engine): generate Talos PKI + machine config from the pack`
  - `391f225` `feat(engine): Talos lifecycle client (apply/bootstrap/kubeconfig)`
  - `876e5ee` `chore(engine): drop I3 work-in-progress and tidy modules`
  - `823267e` `feat(engine): apply cluster storage (local-path) after bootstrap`
- Working tree clean. `go build ./...`, `go vet ./...`, `go test -race ./...`
  all pass (`make check`).

## Live drill — 2026-11-01 (certificate stack, resumed install)

The 0.2.6 engine added a `cert-manager` step between `storage` and `helm`
(cert-manager CRDs applied server-side, cert-manager and the OVH DNS-01 webhook
installed from the pack, both waited on; see
`Naslos-Linux/.kilo/plans/1793555100000-installer-cert-manager-pack.md`).

Validated by **resuming the existing 0.2.5 install** on `192.168.1.117` with
the 0.2.5 pack embedded in the local build:

```
printf '<placeholder-policy-valid>\n' | ./dist/naslos-install \
  --node-ip 192.168.1.117 --domain naslos.local --admin-user admin \
  --admin-password-stdin --install-disk /dev/vda --confirm-wipe /dev/vda \
  --resume --state-dir ~/.config/naslos-install --json-progress
```

Result: `cert-manager` (chart `cert-manager-v1.18.2`) and
`cert-manager-webhook-ovh` (0.9.17) both `deployed` in `cert-manager`; the four
deployments (`cert-manager`, `-cainjector`, `-webhook`, `-webhook-ovh`) 1/1
Ready; 6 cert-manager CRDs present; `RoleBinding naslos-ovh-webhook-secret-reader`
in `naslos-apps` bound to `cert-manager/cert-manager-webhook-ovh`; the run then
skipped every already-done step and completed to `done` without re-keying the
node or touching its data. No OVH credential is needed at install time (the
webhook is credential-less); issuing a real certificate still requires OVH
credentials on the Domains page.

Known gap found during the drill: `Input.Validate` requires a policy-valid
`--admin-password` even when the `admin` step is already done, so a resume needs
a throwaway value. A later change should require the password only when the
admin step is pending.

## Live drill — 2026-10-03 (validated)

The engine was run against a **freshly booted maintenance Talos VM**
(`192.168.1.117`, Talos v1.14.0 maintenance; VNC console on `192.168.1.2:5900`)
with the published `v0.1.0` pack:

```
./dist/naslos-install --node-ip 192.168.1.117 --domain naslos.local \
  --admin-user admin --admin-password-stdin --install-disk /dev/vda --state-dir /tmp/naslos-drill-state
```

Steps config → pack → preflight → machine-config → talos-config →
talos-install → bootstrap → kubeconfig → cni → storage all succeeded. Verified
with the fetched kubeconfig: node `talos-6r3-5y2` **Ready** at Talos v1.14.1 /
k8s v1.37.0, Cilium + CoreDNS Running, StorageClass `local-path (default)`,
`local-path-provisioner` 1/1 Running, namespace `local-path-storage` labeled
`pod-security.kubernetes.io/enforce=privileged`.

**I4 (Helm) then validated against the same cluster** (branch
`feat/engine-helm-install`): `internal/helm` extracted the pack chart, merged
`values.yaml` → `values-installer.yaml` → engine overrides, pre-created the
`naslos` namespace + `naslos-talosconfig` Secret, and installed release `naslos`
(Helm revision 2, `deployed`). Live result: all pods Running, `/` → 401
redirect to Authelia, `/authelia/` → 200, `/api/health` → 200. Two SDK details
mattered: `SkipSchemaValidation` (the authelia subchart's schema has an offline
external `$ref`) and **not** using Helm `Wait` — the OpenLDAP bootstrap is a
post-install hook, so waiting on Authelia before the hook runs deadlocks; the
engine now runs the hook and waits for the workloads itself. The engine then
stops at the `admin` step (I5).

**I5 (admin + TOTP) then validated against the same cluster** (branch
`feat/engine-admin-totp`): `internal/bootstrap` created `admin` through the
owner-gated API from `deploy/naslos-terminal` (proxy secret + owner headers,
verified with `GET /api/users`) and generated the TOTP device with
`authelia storage user totp generate admin --issuer naslos.local` in
`naslos-authelia-0`. The contract's spike passed: `POST /authelia/api/firstfactor`
(LDAP password) → 200 and `POST /authelia/api/secondfactor/totp` (code computed
from the CLI-generated secret) → 200 with a redirect, so a CLI device works
without web enrolment. `internal/k8s` gained SPDY `Exec`, `SecretValue` and
`PodForDeployment`. The engine then stops at `resolver` (I6).

**I6 (resolver + recovery ZIP) then implemented** (branch
`feat/engine-resolver-archive`): `internal/resolver` manages a single
marker-owned hosts line and writes `/etc/hosts` best-effort (fallback line shown
on failure; elevation is left to the OS); `internal/archive` writes
`naslos-recovery-<domain>-<stamp>.zip` with the Talos credentials, kubeconfig,
schematic, ISO.md and README (no admin password; buddy-identity KEK warning).
The engine finishes with a `done` event carrying `data.loginUrl`. The ZIP built
from the real drill state dir with every member. **The engine now completes the
whole flow**, stopping only where OS elevation is required.

**Bug found and fixed in the same drill:** `//go:embed *` in
`installpack/embed.go` silently drops files whose names begin with `_` or `.`,
so Helm's `charts/naslos/templates/_helpers.tpl` was missing from the embedded
pack and every real install failed at "checksum lists a missing member". The
directive is now `//go:embed all:*`, with `TestEmbeddedPackVerifies` (runs when
a pack is present; wired into the ci.yml pack-build job). Note the drill
surfaced this only because the pack was actually embedded and verified end to
end — the unit tests use a synthetic FS.

Minor observation (not fixed): the local-path manifest's Deployment is applied
before the namespace PSA label, so the first apply logs a non-fatal
`would violate PodSecurity "restricted"` warning. Sequential (namespace → label
→ workload) apply would silence it.

### Implemented and verified

| Package | What | Verified by |
| --- | --- | --- |
| `internal/config` | install inputs + validation (IPv4, domain, NetBIOS name, Authelia password policy), derivations (`ShortName`, `Subnet24`, `AutheliaURL`) | unit tests |
| `internal/event` | NDJSON progress protocol (`step/status/pct/msg`, terminal `done`, `error`) | unit tests |
| `internal/installpack` | parse `metadata.json`, sha256-verify every member, refuse talosVersion/schematicId skew, render `{{NODE_SUBNET}}`/`{{INSTALL_DISK}}`, read members, extract | unit tests + real `0.1.0` pack |
| `internal/otpauth` | parse Authelia's `otpauth://` output (base32 + >20-byte secret) | unit tests |
| `internal/preflight` | classify node: `:6443` => installed, else `:50000` => maintenance | unit tests |
| `internal/state` | `state.json` (0600), resumable step status, exclusive lock | unit tests |
| `internal/talosconfig` | persist/reuse Talos secrets bundle (never re-key), generate control plane from the pack patch via `pkg/machinery`, skip `UnattendedInstallConfig`, fill talosconfig endpoints | unit tests + parity vs `talosctl gen config` |
| `internal/talosclient` | maintenance-mode client: apply / wait-for-API / bootstrap / kubeconfig / service states; already-bootstrapped = success | unit tests (fake API) |
| `internal/k8s` | server-side apply of pack manifests (discovery-backed dynamic client), namespace label merge, default StorageClass annotation, Deployment/StatefulSet/DaemonSet ready waits, SPDY `Exec`, `SecretValue`, `PodForDeployment`, namespace/secret ensure | unit tests (recording dynamic client); exec/pod-resolution exercised live |
| `internal/helm` | pack chart install: values merge + engine overrides, TakeOwnership, idempotent Upgrade, CRDs on | unit tests (values merge/overrides); live install validated |
| `internal/bootstrap` | first admin via the owner API (exec `curl`) + TOTP device generation (`authelia … totp generate`) | unit tests (fake execer); live create + TOTP login validated |
| `internal/resolver` | marker-owned hosts line upsert/remove + best-effort write | unit tests |
| `internal/archive` | recovery ZIP (Talos credentials, kubeconfig, schematic, ISO.md, README; no admin password) | unit test + live build from the drill state dir |
| `desktop/` | Tauri v2 shell + Svelte 5 wizard: sidecar spawn/stream/cancel, input → confirm → progress/log → 2FA/QR + recovery-ZIP handoff, error/retry; browser preview with a simulated engine | svelte-check + vite build; `cargo build`; wizard driven end-to-end in a headless browser |

`cmd/naslos-install` runs: validate → load/verify pack → preflight (skipped in
dry-run) → render machine config → generate Talos config → maintenance Dial →
Apply → authenticated Dial → Bootstrap → services → kubeconfig → wait for the
Cilium DaemonSet → apply local-path + PSA label + default StorageClass →
provisioner ready, streaming NDJSON. `--dry-run` stops after config generation;
the real flow runs through the Helm install and fails closed at the `admin` step.

### Not implemented / not wired

- The Talos + Kubernetes lifecycle **was live-drilled on 2026-10-03** (see the
  drill section above) through admin + TOTP; the engine now runs the full flow
  to the `done` event. The hosts-file write is best-effort (no elevation helper
  is wired yet — the fallback line is shown), which is the only OS-dependent
  gap.
- The desktop GUI (I7) and CI (I8a) are done — see below.
- The GUI is **not launched on a real display** in this environment and **not
  bundled per OS** (I8b). It was verified by building the Tauri app and driving
  the built wizard with a headless browser; the engine it drives now reaches the
  Naslos deploy, then stops at `admin` (no handoff screen yet).
- The Traefik CRDs are **not** applied by the engine: they ship in the traefik
  subchart's `crds/` directory and Helm installs them before the chart's Traefik
  custom resources (confirmed with `helm template --include-crds`). Re-check if
  the subchart's CRD packaging ever changes.

## Desktop GUI (I7, added 2026-09-29)

- `desktop/` is the Tauri project root; `desktop/ui/` is the Svelte 5 + Vite +
  Tailwind wizard and `desktop/src-tauri/` is the Rust shell. `desktop/README.md`
  has the dev/build commands.
- The shell spawns the engine as the `naslos-install` sidecar
  (`scripts/build-sidecar.sh` writes `src-tauri/binaries/naslos-install-<triple>`),
  emits `install://stdout` / `install://stderr` / `install://exit`, and kills it
  on `cancel_install`. It defines every engine argument; the webview never
  supplies a shell string (SEC-1).
- The wizard reads the engine's NDJSON. It uses the optional `data` payload
  (contract §5: `totp` → `otpauth`/`secret`, `archive` → `path`, `done` →
  `loginUrl`) with a `msg`-scan fallback; `internal/event` gained the `Data`
  field and `ProgressData` so the engine can emit it.
- `npm run dev` serves the wizard in a browser with a **simulated** engine for
  UI work without Rust; `npm run tauri dev` opens the real window.
- Verified: `npm run check` + `npm run build` clean; `cargo build` and
  `npm run tauri build -- --no-bundle` succeed; the wizard flow was driven with
  Playwright (screenshots of form → confirm → progress → handoff). Not run on a
  real display and not bundled per OS (I8b).

## Desktop bundles & VM validation (I8b, 2026-10-03)

`.github/workflows/bundle.yml` (`workflow_dispatch`) builds installable
bundles: **linux (ubuntu-22.04)** → AppImage + deb (old glibc so it runs on
newer distros) and **windows (windows-latest)** → NSIS setup. Both jobs fetch
the latest pack, build the engine sidecar with `scripts/build-sidecar.sh`
(make-free so it runs on Windows) and upload the bundle as an artifact.

Validated on real VMs:

- **Fedora 44 Sway** (`silverblue44`, `.145`): the AppImage runs and the wizard
  renders. The AppImage bundles `usr/bin/naslos-installer` (Tauri) + the 100 MB
  `usr/bin/naslos-install` engine sidecar + webkit2gtk-4.1.
- **Windows 11** (`win11`, `.146`): the NSIS installer installs to
  `%LocalAppData%\Naslos Installer` (`naslos-installer.exe` + `naslos-install.exe`
  + `uninstall.exe`, desktop icon + Start-menu entry); the window opens and the
  wizard renders. **Real defect found:** the first build crashed with
  `STATUS_STACK_BUFFER_OVERRUN` (0xc0000409, faulting module
  `naslos-installer.exe`) with no message because the release profile had
  `panic = "abort"`; removed, and the rebuild no longer crashes.
  `tauri.conf.json` now declares `nsis` and
  `windows.webviewInstallMode: downloadBootstrapper`.

Not done: attach the bundles to GitHub releases (they are workflow artifacts
today); macOS bundle. Driving the Win11 GUI required a real desktop click — a
WMI/scheduled-task launch (no interactive token) exits silently.

## CI & release (I8a, added 2026-09-27)

- **`ci.yml`** — `make check` on push/PR; a second job resolves the newest
  Naslos-Linux `vX.Y.Z` tag, fetches that pack and runs `make build`; a third
  (`desktop`) builds/type-checks the wizard and `cargo check`s the Tauri shell.
  If no semver tag exists yet (`exit 3`) the pack job warns and skips; any other
  failure, including a checksum mismatch, fails the run.
- **`release.yml`** — on an installer `naslos-v*` tag (a bare `v*` tag is
  refused), `workflow_dispatch` (optional
  `naslos_version` input) and `repository_dispatch: naslos-release`. It resolves
  the newest Naslos-Linux `vX.Y.Z` tag, fetches + verifies the pack, cross-builds
  linux/darwin/windows (amd64 + arm64) with `make build VERSION=<release tag>`,
  packages tar.gz (zip on Windows) + `checksums.txt`, and publishes a GitHub
  release. Tag-push releases use the pushed tag; dispatch/manual releases use
  `naslos-v<X.Y.Z>`.
- **Tauri JS/Rust parity (2026-12-31).** The first `v0.9.0` installer dispatch
  failed at `tauri build` because Dependabot bumped `@tauri-apps/api` and
  `@tauri-apps/cli` to 2.13.0 while `Cargo.lock` stayed on Rust `tauri` 2.12.7;
  the Tauri CLI requires the JS API/CLI minor to match the Rust crate minor.
  Repo pins `@tauri-apps/api` 2.12.5 and `@tauri-apps/cli` 2.12.6 (matching
  `tauri` 2.12.7). `scripts/check-tauri-versions.sh` runs in CI (`test` and
  `desktop`), `release.yml` prepare and `bundle.yml` so drift fails before
  bundles are built; `dependabot.yml` ignores automatic minor/major bumps of the
  two npm Tauri packages (patch only) so the Rust and npm Tauri versions are
  bumped as a pair.
- **Always-latest pack.** `scripts/fetch-install-pack.sh` with no `PACK_VERSION`
  resolves the newest `vX.Y.Z` tag (`PACK_TAG` overrides; non-semver tags like
  the current `latest` release are ignored). The **Makefile** reads
  `installpack/metadata.json` and defaults `TALOS_VERSION` / `SCHEMATIC_ID` from
  it, so the FR-INSTALL-02 gate matches the embedded pack; the `v1.14.1` /
  schematic constants are only the no-pack fallback. Targets: `make
  fetch-latest-pack` (auto) and `make fetch-pack PACK_VERSION=x.y.z` (pin).
- **Cross-repo trigger.** `Naslos-Linux/.github/workflows/install-pack.yml` now
  sends a `repository_dispatch` to this repo after attaching the pack. It needs
  the `INSTALLER_DISPATCH_TOKEN` secret (fine-grained PAT with
  `Contents: read and write` / `Actions: write` on `AessemOps/Naslos-Installer`);
  the step is skipped when the secret is absent. **Not yet configured** — create
  the secret in Naslos-Linux to enable automatic rebuilds.
- **Naslos-Linux tags must be semver `vX.Y.Z`.** The only release so far is tag
  `latest` (name "Alpha001") with no assets, so the pack job currently warns and
  skips. Create a `vX.Y.Z` tag to publish a pack and light up both pipelines.

## Spike results (validated 2026-09-27)

- **TOTP (live VM `192.168.1.117`).** In `naslos-authelia-0`,
  `authelia storage user totp generate <uid> --issuer <domain>` works with the
  pod env (`X_AUTHELIA_CONFIG=/configuration.yaml`,
  `X_AUTHELIA_CONFIG_FILTERS=template`, `AUTHELIA_STORAGE_ENCRYPTION_KEY_FILE`),
  prints
  `... with URI 'otpauth://totp/<issuer>:<uid>?algorithm=SHA1&digits=6&issuer=<issuer>&period=30&secret=<BASE32>'`,
  and `... totp delete <uid>` removes it. Verified reversibly with a throwaway
  username; the admin device was untouched. The Authelia image **has `/bin/sh`**
  (the earlier “distroless” note was wrong), but stay binary-direct per SEC-1.
  Portal acceptance of a CLI device is still to confirm in the e2e drill.
- **Machine-config generation (offline, real `0.1.0` pack).**
  `internal/talosconfig` output matches `talosctl gen config` (same patch,
  UIC stripped) for `KubeNodeConfig`, `KubeProxyConfig`, `ResolverConfig`,
  `KubeInlineManifestConfig`, `KubeFlannelCNIConfig` and the machine
  install/kernel/network subset.

## Gotchas (hard-won — read before continuing)

1. **`NewInput`'s 3rd arg is the Kubernetes version, not the Talos version.**
   `generate.NewInput(cluster, endpoint, kubernetesVersion, ...)`. Passing the
   Talos version bakes `registry.k8s.io/kube-proxy:vv1.14.1`. Use
   `constants.DefaultKubernetesVersion` and set the Talos feature set with
   `generate.WithVersionContract(config.ParseContractFromVersion(talosVersion))`.
2. **`gen config` leaves `talosconfig` endpoints empty.** The engine fills
   `contexts[context].Endpoints = [nodeIP]` (mirrors `bootstrap/vm/talosconfig-pod`)
   so the recovery/API copies work without `--endpoints`.
3. **Never regenerate the secrets bundle.** It is persisted to
   `<state-dir>/talos-secrets.json` and reloaded; regenerating orphans an
   installed node (`certificate signed by unknown authority`).
4. **`UnattendedInstallConfig`** is skipped with
   `generate.WithSkipUnattendedInstallConfig(true)` (the Makefile otherwise
   strips it with Python).
5. **`bootstrap`**: treat “already bootstrapped”/gRPC `AlreadyExists` as success,
   but **do not** swallow `unknown authority` (wrong PKI) — see
   `internal/talosclient` tests.
6. **The pack is not published yet.** `make fetch-latest-pack` resolves the
   newest Naslos-Linux `vX.Y.Z` tag; there is none yet (only a non-semver
   `latest` release with no assets), so it fails. Until a `vX.Y.Z` release
   exists, build the pack locally in `Naslos-Linux` (`make install-pack`) and
   point the engine at it with `--pack-dir dist/…` (extract with
   `--strip-components=1`), or `PACK_VERSION=x.y.z make fetch-pack`.

## How to run it now (local)

```bash
# In Naslos-Linux:
make install-pack                       # -> dist/naslos-install-pack-0.1.0.tar.gz
mkdir -p /tmp/pack && tar -xzf dist/naslos-install-pack-0.1.0.tar.gz -C /tmp/pack --strip-components=1

# In Naslos-Installer:
make check
echo 'Correct1' | go run ./cmd/naslos-install \
  --node-ip 192.168.1.117 --domain naslos.local \
  --admin-user admin --admin-password-stdin --install-disk /dev/vda \
  --dry-run --pack-dir /tmp/pack --state-dir /tmp/installer-state
```

## Next steps (in order)

1. **I8b** Tauri per-OS bundles (AppImage/deb/rpm, dmg/app, msi/exe); the engine
   release CI (I8a) and the Tauri shell (I7) are done.
2. Optional: wire an elevation helper for the hosts-file write
   (`pkexec`/`sudo`/`osascript`/UAC); today it is best-effort with a fallback
   line.
3. Create the `INSTALLER_DISPATCH_TOKEN` secret (already needed on the
   Naslos-Linux side) and keep the install pack released for the newest
   `vX.Y.Z` tag. Then add image digests to `values-installer.yaml` (NAS-022).

## Conventions / gates

- Every change: `gofmt -l .` clean, `go vet ./...`, `go test -race ./...`
  (`make check`). Add the module to its own audit script when one exists.
- Work on a branch, open a PR against `main`. Conventional Commits.
- Keep the contract in sync: a change to a name/payload/command in
  `Naslos-Linux/docs/installer-contract.md` must update the engine in the same
  release.

## Session caveat

The engine compiles and unit-tests pass. The Talos lifecycle and the storage
step are wired but **no node has been touched**. Treat PR #1 as **not
live-validated** — the next session must run the live drill on a fresh node
before relying on it.
