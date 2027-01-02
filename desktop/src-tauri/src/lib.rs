//! Tauri shell for the Naslos installer.
//!
//! The shell owns no install logic: it spawns the `naslos-install` sidecar,
//! forwards the engine's newline-delimited JSON progress to the webview as
//! `install://stdout`/`install://stderr` events, emits `install://exit` when the
//! child ends, and terminates the child on `cancel_install`
//! (docs/installer-contract.md §5). All command arguments are defined here; the
//! webview never supplies a shell string (SEC-1).

use std::collections::HashMap;
use std::fmt;
use std::net::Ipv4Addr;
use std::sync::atomic::{compiler_fence, AtomicBool, AtomicU64, Ordering};
use std::sync::{Arc, Mutex};
use std::time::Duration;

use serde::{Deserialize, Serialize};
use tauri::{AppHandle, Emitter, Manager, State};
use tauri_plugin_shell::process::{CommandChild, CommandEvent};
use tauri_plugin_shell::ShellExt;

#[cfg(unix)]
extern "C" {
    fn kill(pid: i32, sig: i32) -> i32;
}

#[cfg(unix)]
const SIGTERM: i32 = 15;

/// InstallInput mirrors the engine's CLI inputs (internal/config.Input).
#[derive(Clone, Deserialize)]
#[serde(rename_all = "camelCase")]
pub struct InstallInput {
    pub node_ip: String,
    pub domain: String,
    /// Whole-disk device the node installs to; validated by the shell and
    /// engine and confirmed with `--confirm-wipe`.
    pub install_disk: String,
    /// Move the saved state aside and install fresh.
    #[serde(default)]
    pub reinstall: bool,
    #[serde(default)]
    pub name: String,
    pub admin_user: String,
    pub admin_password: String,
    #[serde(default)]
    pub add_resolver: bool,
    #[serde(default)]
    pub node_fingerprint: String,
    #[serde(default)]
    pub recovery_passphrase: String,
}

impl fmt::Debug for InstallInput {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        f.debug_struct("InstallInput")
            .field("node_ip", &self.node_ip)
            .field("domain", &self.domain)
            .field("install_disk", &self.install_disk)
            .field("reinstall", &self.reinstall)
            .field("name", &self.name)
            .field("admin_user", &self.admin_user)
            .field("admin_password", &"[REDACTED]")
            .field("add_resolver", &self.add_resolver)
            .field("node_fingerprint", &self.node_fingerprint)
            .field(
                "recovery_passphrase",
                if self.recovery_passphrase.is_empty() {
                    &""
                } else {
                    &"[REDACTED]"
                },
            )
            .finish()
    }
}

/// Overwrites a String's heap buffer with NUL bytes before clearing it so
/// secrets do not linger in freed memory.
fn zeroize_string(s: &mut String) {
    // SAFETY: 0x00 bytes are valid UTF-8 (NUL), and we clear the String
    // immediately afterward.
    unsafe {
        s.as_bytes_mut().fill(0);
    }
    compiler_fence(Ordering::SeqCst);
    s.clear();
}

struct ZeroizeOnDrop<'a>(&'a mut String);

impl Drop for ZeroizeOnDrop<'_> {
    fn drop(&mut self) {
        zeroize_string(self.0);
    }
}

/// RAII guard for an AtomicBool concurrency gate.
struct BusyGuard<'a>(&'a AtomicBool);

impl<'a> BusyGuard<'a> {
    fn try_acquire(flag: &'a AtomicBool) -> Option<Self> {
        flag.compare_exchange(false, true, Ordering::SeqCst, Ordering::SeqCst)
            .ok()
            .map(|_| Self(flag))
    }
}

impl Drop for BusyGuard<'_> {
    fn drop(&mut self) {
        self.0.store(false, Ordering::SeqCst);
    }
}

fn validate_node_ip(ip: &str) -> Result<(), String> {
    let parsed: Ipv4Addr = ip
        .trim()
        .parse()
        .map_err(|_| format!("node IP {:?} is not a valid IPv4 address", ip))?;
    if parsed.is_unspecified()
        || parsed.is_loopback()
        || parsed.is_link_local()
        || parsed.is_multicast()
        || parsed.is_broadcast()
    {
        return Err(format!("node IP {:?} is not a unicast host address", ip));
    }
    Ok(())
}

fn is_valid_dns_label(label: &str) -> bool {
    let bytes = label.as_bytes();
    if bytes.is_empty() || bytes.len() > 63 {
        return false;
    }
    let first = bytes[0];
    let last = bytes[bytes.len() - 1];
    if !first.is_ascii_alphanumeric() || !last.is_ascii_alphanumeric() {
        return false;
    }
    bytes
        .iter()
        .all(|&b| b.is_ascii_lowercase() || b.is_ascii_digit() || b == b'-')
}

fn validate_domain(domain: &str) -> Result<(), String> {
    let trimmed = domain.trim();
    if trimmed.is_empty() {
        return Err("domain is required".into());
    }
    if trimmed.contains([' ', '\t', '\r', '\n', '/', ':']) {
        return Err(format!("domain {:?} must be a bare hostname", domain));
    }
    let lower = trimmed.to_ascii_lowercase();
    for label in lower.split('.') {
        if !is_valid_dns_label(label) {
            return Err(format!(
                "domain {:?} has an invalid label {:?}",
                domain, label
            ));
        }
    }
    Ok(())
}

fn validate_admin_user(user: &str) -> Result<(), String> {
    let bytes = user.as_bytes();
    if bytes.is_empty() || bytes.len() > 32 {
        return Err("admin user must be 1-32 characters".into());
    }
    if !bytes[0].is_ascii_alphabetic() {
        return Err("admin user must start with a letter".into());
    }
    if !bytes
        .iter()
        .all(|&b| b.is_ascii_alphanumeric() || matches!(b, b'.' | b'_' | b'-'))
    {
        return Err("admin user contains an invalid character".into());
    }
    Ok(())
}

fn validate_install_disk(disk: &str) -> Result<(), String> {
    if !disk.starts_with("/dev/") || disk == "/dev/" {
        return Err(format!(
            "install disk {:?} must be an absolute path under /dev/",
            disk
        ));
    }
    if disk != disk.trim() || disk.contains([' ', '\t', '\r', '\n']) {
        return Err(format!(
            "install disk {:?} must not contain whitespace",
            disk
        ));
    }
    if disk.contains("..") {
        return Err(format!(
            "install disk {:?} must not contain path traversal",
            disk
        ));
    }
    if !disk.bytes().all(|b| {
        b.is_ascii_alphanumeric() || matches!(b, b'/' | b'.' | b'_' | b'-')
    }) {
        return Err(format!(
            "install disk {:?} contains an unsafe character",
            disk
        ));
    }
    Ok(())
}

fn validate_name(name: &str) -> Result<(), String> {
    let trimmed = name.trim();
    if trimmed.is_empty() {
        return Ok(());
    }
    let bytes = trimmed.as_bytes();
    if bytes.len() > 15
        || !bytes[0].is_ascii_alphanumeric()
        || !bytes
            .iter()
            .all(|&b| b.is_ascii_alphanumeric() || b == b'-')
    {
        return Err("advertised name must be 1-15 letters, digits or hyphens".into());
    }
    Ok(())
}

fn validate_fingerprint(fp: &str) -> Result<(), String> {
    let trimmed = fp.trim();
    if trimmed.is_empty() {
        return Ok(());
    }
    let upper = trimmed.to_ascii_uppercase();
    let stripped = upper.strip_prefix("SHA256:").unwrap_or(&upper);
    let cleaned: String = stripped.chars().filter(|&c| c != ':').collect();
    if cleaned.len() != 64 || !cleaned.bytes().all(|b| b.is_ascii_hexdigit()) {
        return Err("node fingerprint must be a 64-character SHA-256 hex digest".into());
    }
    Ok(())
}

fn validate_install_input(input: &InstallInput, resume: bool) -> Result<(), String> {
    if input.reinstall && resume {
        return Err("reinstall and resume are mutually exclusive".into());
    }
    validate_node_ip(&input.node_ip)?;
    validate_domain(&input.domain)?;
    validate_install_disk(&input.install_disk)?;
    validate_admin_user(&input.admin_user)?;
    validate_name(&input.name)?;
    validate_fingerprint(&input.node_fingerprint)?;
    if input.admin_password.contains(['\r', '\n']) {
        return Err("administrator password must not contain line breaks".into());
    }
    if input.recovery_passphrase.contains(['\r', '\n']) {
        return Err("recovery passphrase must not contain line breaks".into());
    }
    if (!resume || input.reinstall) && input.admin_password.is_empty() {
        return Err("administrator password is required".into());
    }
    Ok(())
}

#[derive(Debug, Clone, Serialize)]
#[serde(rename_all = "camelCase")]
struct ExitPayload {
    run_id: u64,
    code: Option<i32>,
    success: bool,
}

#[derive(Debug, Clone, Serialize)]
#[serde(rename_all = "camelCase")]
struct OutputPayload {
    run_id: u64,
    line: String,
}

#[derive(Debug, Clone, Serialize)]
#[serde(rename_all = "camelCase")]
struct StartedPayload {
    run_id: u64,
}

#[derive(Debug, Clone, Serialize, Deserialize)]
#[serde(rename_all = "camelCase")]
struct PackInfo {
    #[serde(default)]
    version: String,
    #[serde(default)]
    talos_version: String,
    #[serde(default)]
    schematic_id: String,
    #[serde(default)]
    iso_url: String,
    #[serde(default)]
    iso_urls: HashMap<String, String>,
    #[serde(default)]
    iso_sha256: String,
    #[serde(default)]
    embedded: bool,
}

/// Whether the finishing run owns the slot. After cancel + retry the old run's
/// exit task must not clear the new run's slot, or the retry becomes
/// uncancellable and its events are attributed to the wrong attempt.
fn owns_slot(owner: Option<u64>, finished: u64) -> bool {
    owner == Some(finished)
}

/// One running engine. The id lets the exit task clear the slot only if it
/// still owns it: after cancel + retry the old task must not wipe the new run.
struct Running {
    run_id: u64,
    child: CommandChild,
    exited: Arc<AtomicBool>,
}

#[derive(Clone, Default, Serialize)]
#[serde(rename_all = "camelCase")]
struct HandoffSecret {
    otpauth_uri: Option<String>,
    secret: Option<String>,
}

impl Drop for HandoffSecret {
    fn drop(&mut self) {
        if let Some(ref mut s) = self.otpauth_uri {
            zeroize_string(s);
        }
        if let Some(ref mut s) = self.secret {
            zeroize_string(s);
        }
    }
}

#[derive(Debug, Clone, Serialize)]
#[serde(rename_all = "camelCase")]
struct NodeProbeResult {
    disks: Vec<DiskInfo>,
    fingerprint: Option<String>,
}

#[derive(Debug, Clone, Serialize)]
#[serde(rename_all = "camelCase")]
struct InterruptedInstall {
    node_ip: String,
    domain: String,
    install_disk: String,
    admin_user: String,
    can_resume: bool,
}

/// EngineState holds the running sidecar so it can be cancelled and guards
/// against concurrent sidecar invocations.
#[derive(Default)]
struct EngineState {
    child: Mutex<Option<Running>>,
    next_run: AtomicU64,
    listing_disks: AtomicBool,
    cancelling: AtomicBool,
    pending_totp: Mutex<HashMap<u64, HandoffSecret>>,
}

/// start_install spawns the engine sidecar and streams its output. It refuses to
/// start a second install while one is running, and waits briefly if a previous
/// cancel is still inside its SIGTERM grace period so a quick retry does not
/// collide with the exiting engine's state directory lock.
#[tauri::command]
async fn start_install(
    app: AppHandle,
    state: State<'_, EngineState>,
    mut input: InstallInput,
    resume: bool,
) -> Result<u64, String> {
    // Ensure the password buffer is always wiped when this command returns,
    // including on validation, concurrency, or spawn errors.
    let validation_result = validate_install_input(&input, resume);
    if let Err(err) = validation_result {
        zeroize_string(&mut input.admin_password);
        zeroize_string(&mut input.recovery_passphrase);
        return Err(err);
    }

    let mut admin_password = std::mem::take(&mut input.admin_password);
    let _pw_guard = ZeroizeOnDrop(&mut admin_password);
    let mut recovery_passphrase = std::mem::take(&mut input.recovery_passphrase);
    let _rec_guard = ZeroizeOnDrop(&mut recovery_passphrase);

    if state.cancelling.load(Ordering::SeqCst) {
        let deadline = tokio::time::Instant::now() + Duration::from_millis(3000);
        while state.cancelling.load(Ordering::SeqCst) && tokio::time::Instant::now() < deadline {
            tokio::time::sleep(Duration::from_millis(50)).await;
        }
        if state.cancelling.load(Ordering::SeqCst) {
            return Err("the previous install is still stopping; please try again".into());
        }
    }

    // Hold the lock across check + spawn + store. Releasing between the check
    // and the store let two concurrent invokes both start an engine, and only
    // one was tracked (so the other could not be cancelled).
    let mut guard = state.child.lock().map_err(|e| e.to_string())?;
    if guard.is_some() {
        return Err("an install is already running".into());
    }
    let run_id = state.next_run.fetch_add(1, Ordering::SeqCst) + 1;

    let mut args = vec![
        "--node-ip".to_string(),
        input.node_ip.trim().to_string(),
        "--domain".to_string(),
        input.domain.trim().to_string(),
        "--admin-user".to_string(),
        input.admin_user,
        "--install-disk".to_string(),
        input.install_disk.clone(),
        // The wizard's confirm screen requires an explicit checkbox, so the
        // desktop always confirms; the engine still validates it matches.
        "--confirm-wipe".to_string(),
        input.install_disk.clone(),
        "--admin-password-stdin".to_string(),
        "--json-progress".to_string(),
    ];
    if input.reinstall {
        args.push("--reinstall".to_string());
    } else if resume {
        // Retry after a failed install must resume the persisted state; without
        // this the preflight sees an installed node and refuses to continue.
        args.push("--resume".to_string());
    }
    if !input.name.trim().is_empty() {
        args.push("--name".to_string());
        args.push(input.name.trim().to_string());
    }
    if input.add_resolver {
        args.push("--add-resolver".to_string());
    }
    if !input.node_fingerprint.trim().is_empty() {
        args.push("--node-fingerprint".to_string());
        args.push(input.node_fingerprint.trim().to_string());
    }

    let mut sidecar = app
        .shell()
        .sidecar("naslos-install")
        .map_err(|e| e.to_string())?
        .args(args);
    if !_rec_guard.0.is_empty() {
        sidecar = sidecar.env("NASLOS_RECOVERY_PASSPHRASE", _rec_guard.0.as_str());
    }
    let (mut rx, mut child) = sidecar.spawn().map_err(|e| e.to_string())?;
    drop(_rec_guard);
    // The password must never be an argv element: it is visible in the process
    // list and in any audit log of this process. One line on stdin instead.
    let mut line = format!("{}\n", _pw_guard.0);
    let write_result = child.write(line.as_bytes());
    zeroize_string(&mut line);
    drop(_pw_guard);
    if let Err(e) = write_result {
        let _ = child.kill();
        return Err(format!("sending the administrator password to the engine: {e}"));
    }

    let exited = Arc::new(AtomicBool::new(false));
    *guard = Some(Running {
        run_id,
        child,
        exited: Arc::clone(&exited),
    });
    drop(guard);

    let _ = app.emit("install://run", StartedPayload { run_id });

    let handle = app.clone();
    tauri::async_runtime::spawn(async move {
        let mut terminated = false;
        while let Some(event) = rx.recv().await {
            match event {
                CommandEvent::Stdout(bytes) => {
                    let raw_line = String::from_utf8_lossy(&bytes).trim_end().to_string();
                    let emitted_line = intercept_totp_line(&handle, run_id, &raw_line);
                    let _ = handle.emit(
                        "install://stdout",
                        OutputPayload {
                            run_id,
                            line: emitted_line,
                        },
                    );
                }
                CommandEvent::Stderr(bytes) => {
                    let line = String::from_utf8_lossy(&bytes).trim_end().to_string();
                    let _ = handle.emit("install://stderr", OutputPayload { run_id, line });
                }
                CommandEvent::Error(err) => {
                    let _ = handle.emit("install://stderr", OutputPayload { run_id, line: err });
                }
                CommandEvent::Terminated(payload) => {
                    exited.store(true, Ordering::SeqCst);
                    let code = payload.code;
                    let _ = handle.emit(
                        "install://exit",
                        ExitPayload {
                            run_id,
                            code,
                            success: code == Some(0),
                        },
                    );
                    terminated = true;
                }
                _ => {}
            }
        }
        exited.store(true, Ordering::SeqCst);
        if !terminated {
            let _ = handle.emit(
                "install://exit",
                ExitPayload {
                    run_id,
                    code: None,
                    success: false,
                },
            );
        }
        if let Some(state) = handle.try_state::<EngineState>() {
            if let Ok(mut guard) = state.child.lock() {
                // Only this run may clear the slot. A cancelled run's exit task
                // used to set it to None after a retry had stored a new child,
                // making the retry uncancellable and delivering stale events.
                if owns_slot(guard.as_ref().map(|r| r.run_id), run_id) {
                    *guard = None;
                }
            }
        }
    });

    Ok(run_id)
}

#[derive(Debug, Clone, Serialize, Deserialize)]
#[serde(rename_all = "camelCase")]
struct DiskInfo {
    device: String,
    size: u64,
    // The engine omits empty strings (`omitempty`); a VM disk often has no
    // model, so requiring these fields made Detect fail on real hardware.
    #[serde(default)]
    model: String,
    #[serde(default)]
    serial: String,
    #[serde(default)]
    transport: String,
    #[serde(default)]
    rotational: bool,
    #[serde(default)]
    readonly: bool,
    #[serde(default)]
    cdrom: bool,
}

/// Intercepts a `step == "totp"` NDJSON line from the sidecar, stashes its
/// `otpauth`/`secret` payload in `EngineState.pending_totp` for one-shot
/// retrieval via `take_handoff_secret`, and strips the secret fields before
/// emitting `install://stdout` so TOTP secrets are never broadcast globally.
fn intercept_totp_line(handle: &AppHandle, run_id: u64, line: &str) -> String {
    let Ok(mut val) = serde_json::from_str::<serde_json::Value>(line) else {
        return line.to_string();
    };
    let is_totp = val.get("step").and_then(|s| s.as_str()) == Some("totp");
    if !is_totp {
        return line.to_string();
    }
    let Some(data) = val.get_mut("data").and_then(|d| d.as_object_mut()) else {
        return line.to_string();
    };
    let otpauth = data
        .remove("otpauth")
        .and_then(|v| v.as_str().map(str::to_string));
    let secret = data
        .remove("secret")
        .and_then(|v| v.as_str().map(str::to_string));
    if otpauth.is_some() || secret.is_some() {
        if let Some(state) = handle.try_state::<EngineState>() {
            if let Ok(mut map) = state.pending_totp.lock() {
                map.insert(
                    run_id,
                    HandoffSecret {
                        otpauth_uri: otpauth,
                        secret,
                    },
                );
            }
        }
        data.insert("totpReady".into(), serde_json::Value::String("true".into()));
        if let Ok(redacted) = serde_json::to_string(&val) {
            return redacted;
        }
    }
    line.to_string()
}

/// One-shot retrieval of the TOTP handoff secret for `run_id`, removing it from
/// Rust memory immediately upon read.
#[tauri::command]
fn take_handoff_secret(
    state: State<'_, EngineState>,
    run_id: u64,
) -> Result<Option<HandoffSecret>, String> {
    let mut map = state.pending_totp.lock().map_err(|e| e.to_string())?;
    Ok(map.remove(&run_id))
}

/// probe_node runs `--list-disks` and returns both the node's whole disks and
/// its maintenance `:50000` TLS certificate SHA-256 fingerprint.
#[tauri::command]
async fn probe_node(
    app: AppHandle,
    state: State<'_, EngineState>,
    node_ip: String,
) -> Result<NodeProbeResult, String> {
    validate_node_ip(&node_ip)?;
    let _busy = BusyGuard::try_acquire(&state.listing_disks)
        .ok_or_else(|| "a disk scan is already running".to_string())?;

    let trimmed_ip = node_ip.trim();
    let sidecar = app
        .shell()
        .sidecar("naslos-install")
        .map_err(|e| e.to_string())?;
    let (mut rx, child) = sidecar
        .args(["--node-ip", trimmed_ip, "--list-disks"])
        .spawn()
        .map_err(|e| e.to_string())?;

    let collect = async {
        let mut disks: Vec<DiskInfo> = Vec::new();
        let mut fingerprint: Option<String> = None;
        while let Some(event) = rx.recv().await {
            match event {
                CommandEvent::Stdout(bytes) => {
                    let text = String::from_utf8_lossy(&bytes).to_string();
                    for line in text.lines() {
                        let Ok(value) = serde_json::from_str::<serde_json::Value>(line) else {
                            continue;
                        };
                        if let Some(err) = value.get("error") {
                            let msg = err
                                .get("msg")
                                .and_then(|m| m.as_str())
                                .unwrap_or("listing disks failed");
                            return Err(msg.to_string());
                        }
                        if let Some(data) = value.get("data") {
                            if let Some(raw) = data.get("disks").and_then(|d| d.as_str()) {
                                disks = serde_json::from_str(raw)
                                    .map_err(|e| format!("parsing the disk list: {e}"))?;
                            }
                            if let Some(fp) = data.get("fingerprint").and_then(|f| f.as_str()) {
                                if !fp.trim().is_empty() {
                                    fingerprint = Some(fp.trim().to_string());
                                }
                            }
                        }
                    }
                }
                CommandEvent::Terminated(_) => break,
                _ => {}
            }
        }
        Ok(NodeProbeResult { disks, fingerprint })
    };

    let result = tokio::time::timeout(Duration::from_secs(30), collect).await;
    let _ = child.kill();
    match result {
        Ok(inner) => inner,
        Err(_) => Err("timed out probing the node".into()),
    }
}

fn default_state_dir() -> Option<std::path::PathBuf> {
    #[cfg(target_os = "macos")]
    {
        std::env::var_os("HOME").map(|h| {
            std::path::PathBuf::from(h)
                .join("Library")
                .join("Application Support")
                .join("naslos-install")
        })
    }
    #[cfg(target_os = "windows")]
    {
        std::env::var_os("APPDATA")
            .map(|d| std::path::PathBuf::from(d).join("naslos-install"))
    }
    #[cfg(all(unix, not(target_os = "macos")))]
    {
        if let Some(xdg) = std::env::var_os("XDG_CONFIG_HOME") {
            if !xdg.is_empty() {
                return Some(std::path::PathBuf::from(xdg).join("naslos-install"));
            }
        }
        std::env::var_os("HOME")
            .map(|h| std::path::PathBuf::from(h).join(".config").join("naslos-install"))
    }
}

/// Checks whether an incomplete previous install state exists so the UI can
/// offer one-click resume on startup.
#[tauri::command]
fn check_interrupted_install() -> Option<InterruptedInstall> {
    let dir = default_state_dir()?;
    let raw = std::fs::read_to_string(dir.join("state.json")).ok()?;
    let v: serde_json::Value = serde_json::from_str(&raw).ok()?;
    let steps = v.get("steps")?.as_object()?;
    let archive_done = steps
        .get("archive")
        .and_then(|s| s.get("status"))
        .and_then(|s| s.as_str())
        == Some("done");
    if archive_done {
        return None;
    }
    let talos_config_done = steps
        .get("talos-config")
        .and_then(|s| s.get("status"))
        .and_then(|s| s.as_str())
        == Some("done");
    if !talos_config_done {
        return None;
    }
    let input = v.get("input")?;
    let node_ip = input.get("NodeIP").or_else(|| input.get("nodeIp")).and_then(|x| x.as_str())?.to_string();
    let domain = input.get("Domain").or_else(|| input.get("domain")).and_then(|x| x.as_str()).unwrap_or("naslos.local").to_string();
    let admin_user = input.get("AdminUser").or_else(|| input.get("adminUser")).and_then(|x| x.as_str()).unwrap_or("admin").to_string();
    if node_ip.is_empty() {
        return None;
    }
    Some(InterruptedInstall {
        node_ip,
        domain,
        install_disk: String::new(),
        admin_user,
        can_resume: true,
    })
}

/// Removes plaintext Talos/Kubernetes credential files from the local state
/// directory once the user confirms their recovery archive is safely backed up.
#[tauri::command]
fn wipe_state_credentials() -> Result<usize, String> {
    let Some(dir) = default_state_dir() else {
        return Err("cannot locate local state directory".into());
    };
    let mut removed = 0usize;
    for name in [
        "talosconfig",
        "controlplane.yaml",
        "talos-secrets.json",
        "kubeconfig",
        "machine-config.yaml",
    ] {
        let p = dir.join(name);
        if p.is_file() {
            std::fs::remove_file(&p).map_err(|e| format!("removing {name}: {e}"))?;
            removed += 1;
        }
    }
    Ok(removed)
}

/// Opens the folder containing a recovery archive in the OS file manager.
#[tauri::command]
fn reveal_in_folder(path: String) -> Result<(), String> {
    let p = std::path::PathBuf::from(path.trim());
    if !p.exists() {
        return Err("recovery archive path does not exist".into());
    }
    let canonical = std::fs::canonicalize(&p).map_err(|e| e.to_string())?;
    let parent = canonical
        .parent()
        .ok_or_else(|| "cannot resolve parent folder".to_string())?;
    #[cfg(target_os = "macos")]
    {
        std::process::Command::new("open")
            .arg("-R")
            .arg(&canonical)
            .spawn()
            .map_err(|e| e.to_string())?;
    }
    #[cfg(target_os = "windows")]
    {
        use std::os::windows::process::CommandExt;
        std::process::Command::new("explorer")
            .raw_arg(format!("/select,\"{}\"", canonical.display()))
            .spawn()
            .map_err(|e| e.to_string())?;
    }
    #[cfg(all(unix, not(target_os = "macos")))]
    {
        std::process::Command::new("xdg-open")
            .arg(parent)
            .spawn()
            .map_err(|e| e.to_string())?;
    }
    Ok(())
}

/// list_disks runs the engine's read-only `--list-disks` mode and returns the
/// parsed payload. Concurrent disk scans are rejected cleanly.
#[tauri::command]
async fn list_disks(
    app: AppHandle,
    state: State<'_, EngineState>,
    node_ip: String,
) -> Result<Vec<DiskInfo>, String> {
    validate_node_ip(&node_ip)?;
    let _busy = BusyGuard::try_acquire(&state.listing_disks)
        .ok_or_else(|| "a disk scan is already running".to_string())?;

    let trimmed_ip = node_ip.trim();
    let sidecar = app
        .shell()
        .sidecar("naslos-install")
        .map_err(|e| e.to_string())?;
    let (mut rx, child) = sidecar
        .args(["--node-ip", trimmed_ip, "--list-disks"])
        .spawn()
        .map_err(|e| e.to_string())?;

    let collect = async {
        let mut disks: Vec<DiskInfo> = Vec::new();
        while let Some(event) = rx.recv().await {
            match event {
                CommandEvent::Stdout(bytes) => {
                    let text = String::from_utf8_lossy(&bytes).to_string();
                    for line in text.lines() {
                        let Ok(value) = serde_json::from_str::<serde_json::Value>(line) else {
                            continue;
                        };
                        if let Some(err) = value.get("error") {
                            let msg = err
                                .get("msg")
                                .and_then(|m| m.as_str())
                                .unwrap_or("listing disks failed");
                            return Err(msg.to_string());
                        }
                        if let Some(raw) = value
                            .get("data")
                            .and_then(|d| d.get("disks"))
                            .and_then(|d| d.as_str())
                        {
                            disks = serde_json::from_str(raw)
                                .map_err(|e| format!("parsing the disk list: {e}"))?;
                        }
                    }
                }
                CommandEvent::Terminated(_) => break,
                _ => {}
            }
        }
        Ok(disks)
    };

    let result = tokio::time::timeout(Duration::from_secs(30), collect).await;
    let _ = child.kill();
    match result {
        Ok(inner) => inner,
        Err(_) => Err("timed out listing the node's disks".into()),
    }
}

/// pack_info queries the sidecar's `--pack-info` flag so the wizard gets the
/// Talos version, schematic, ISO URL and optional checksum embedded in the
/// engine binary instead of hardcoding them.
#[tauri::command]
async fn pack_info(app: AppHandle) -> Result<PackInfo, String> {
    let sidecar = app
        .shell()
        .sidecar("naslos-install")
        .map_err(|e| e.to_string())?;
    let (mut rx, child) = sidecar
        .args(["--pack-info"])
        .spawn()
        .map_err(|e| e.to_string())?;

    let collect = async {
        let mut stdout = String::new();
        while let Some(event) = rx.recv().await {
            match event {
                CommandEvent::Stdout(bytes) => {
                    stdout.push_str(&String::from_utf8_lossy(&bytes));
                }
                CommandEvent::Terminated(_) => break,
                _ => {}
            }
        }
        let line = stdout
            .lines()
            .find(|l| !l.trim().is_empty())
            .ok_or_else(|| "engine returned no pack metadata".to_string())?;
        serde_json::from_str::<PackInfo>(line).map_err(|e| format!("parsing pack metadata: {e}"))
    };

    let result = tokio::time::timeout(Duration::from_secs(10), collect).await;
    let _ = child.kill();
    match result {
        Ok(inner) => inner,
        Err(_) => Err("timed out reading pack metadata".into()),
    }
}

/// Gracefully asks the engine to exit (SIGTERM on Unix with a brief grace
/// period so the Go process can release its state directory lock) before
/// falling back to a forceful kill.
async fn terminate_child(running: Running) -> Result<(), String> {
    #[cfg(unix)]
    {
        let pid = running.child.pid();
        if pid > 0 && pid <= i32::MAX as u32 {
            // SAFETY: sending SIGTERM to our own spawned child process.
            let rc = unsafe { kill(pid as i32, SIGTERM) };
            if rc == 0 {
                let deadline = tokio::time::Instant::now() + Duration::from_millis(2500);
                while tokio::time::Instant::now() < deadline {
                    if running.exited.load(Ordering::SeqCst) {
                        return Ok(());
                    }
                    tokio::time::sleep(Duration::from_millis(50)).await;
                }
            }
        }
        if running.exited.load(Ordering::SeqCst) {
            return Ok(());
        }
        let _ = running.child.kill();
        Ok(())
    }

    #[cfg(not(unix))]
    {
        running.child.kill().map_err(|e| e.to_string())
    }
}

/// cancel_install terminates the running engine, if any.
#[tauri::command]
async fn cancel_install(state: State<'_, EngineState>) -> Result<(), String> {
    let Some(_cancel_guard) = BusyGuard::try_acquire(&state.cancelling) else {
        return Ok(());
    };
    let running = state.child.lock().map_err(|e| e.to_string())?.take();
    if let Some(running) = running {
        terminate_child(running).await?;
    }
    Ok(())
}

#[cfg_attr(mobile, tauri::mobile_entry_point)]
pub fn run() {
    tauri::Builder::default()
        .plugin(tauri_plugin_shell::init())
        .manage(EngineState::default())
        .invoke_handler(tauri::generate_handler![
            start_install,
            cancel_install,
            list_disks,
            probe_node,
            pack_info,
            take_handoff_secret,
            check_interrupted_install,
            wipe_state_credentials,
            reveal_in_folder
        ])
        .run(tauri::generate_context!())
        .expect("error while running the Naslos installer");
}

#[cfg(test)]
mod tests {
    use std::sync::atomic::AtomicBool;

    use super::{
        owns_slot, validate_admin_user, validate_domain, validate_install_disk,
        validate_install_input, validate_node_ip, zeroize_string, BusyGuard, InstallInput,
        PackInfo,
    };

    fn sample_input() -> InstallInput {
        InstallInput {
            node_ip: "192.0.2.10".into(),
            domain: "example.local".into(),
            install_disk: "/dev/vda".into(),
            reinstall: false,
            name: "nas".into(),
            admin_user: "admin".into(),
            admin_password: "SuperSecretPassword1".into(),
            add_resolver: false,
            node_fingerprint: String::new(),
            recovery_passphrase: String::new(),
        }
    }

    #[test]
    fn a_finished_run_clears_only_its_own_slot() {
        assert!(owns_slot(Some(7), 7));
        // Cancel then retry: run 7's exit must not clear run 8.
        assert!(!owns_slot(Some(8), 7));
        assert!(!owns_slot(None, 7));
    }

    #[test]
    fn install_input_debug_redacts_password() {
        let input = sample_input();
        let formatted = format!("{input:?}");
        assert!(
            !formatted.contains("SuperSecretPassword1"),
            "Debug output leaked admin_password: {formatted}"
        );
        assert!(formatted.contains("[REDACTED]"));
    }

    #[test]
    fn zeroize_string_wipes_and_clears_buffer() {
        let mut secret = String::from("CorrectHorseBattery1");
        let ptr = secret.as_ptr();
        let orig_len = secret.len();
        zeroize_string(&mut secret);
        assert!(secret.is_empty());
        // The capacity is preserved by String::clear(), so inspecting the first
        // orig_len bytes via slice checks they were zeroed in place.
        assert!(secret.capacity() >= orig_len);
        let bytes = unsafe { std::slice::from_raw_parts(ptr, orig_len) };
        assert!(bytes.iter().all(|&b| b == 0));
    }

    #[test]
    fn ipc_input_validation_rejects_bad_values() {
        assert!(validate_node_ip("192.0.2.10").is_ok());
        assert!(validate_node_ip("127.0.0.1").is_err());
        assert!(validate_node_ip("0.0.0.0").is_err());
        assert!(validate_node_ip("not-an-ip").is_err());

        assert!(validate_domain("example.local").is_ok());
        assert!(validate_domain("https://example.local").is_err());
        assert!(validate_domain("bad domain").is_err());
        assert!(validate_domain("").is_err());

        assert!(validate_admin_user("admin").is_ok());
        assert!(validate_admin_user("1admin").is_err());
        assert!(validate_admin_user("admin;id").is_err());

        assert!(validate_install_disk("/dev/vda").is_ok());
        assert!(validate_install_disk("/dev/nvme0n1").is_ok());
        assert!(validate_install_disk("sda").is_err());
        assert!(validate_install_disk("/dev/../etc/passwd").is_err());
        assert!(validate_install_disk("/dev/sda;rm -rf /").is_err());

        let valid = sample_input();
        assert!(validate_install_input(&valid, false).is_ok());

        let mut no_pw = sample_input();
        no_pw.admin_password.clear();
        assert!(validate_install_input(&no_pw, false).is_err());
        assert!(validate_install_input(&no_pw, true).is_ok());

        let mut multiline_pw = sample_input();
        multiline_pw.admin_password = "Pass1\nExtra".into();
        assert!(validate_install_input(&multiline_pw, false).is_err());

        let mut reinstall_and_resume = sample_input();
        reinstall_and_resume.reinstall = true;
        assert!(validate_install_input(&reinstall_and_resume, true).is_err());
    }

    #[test]
    fn busy_guard_prevents_concurrent_runs() {
        let flag = AtomicBool::new(false);
        let guard = BusyGuard::try_acquire(&flag);
        assert!(guard.is_some());
        assert!(BusyGuard::try_acquire(&flag).is_none());
        drop(guard);
        assert!(BusyGuard::try_acquire(&flag).is_some());
    }

    #[test]
    fn pack_info_deserializes_engine_payload() {
        let raw = r#"{"version":"0.9.1","talosVersion":"v1.14.7","schematicId":"abc","isoUrl":"https://factory.talos.dev/image/abc/v1.14.7/metal-amd64.iso","embedded":true}"#;
        let info: PackInfo = serde_json::from_str(raw).expect("parse pack info");
        assert_eq!(info.version, "0.9.1");
        assert_eq!(info.talos_version, "v1.14.7");
        assert!(info.embedded);
        assert!(info.iso_sha256.is_empty());
    }
}

#[cfg(test)]
mod disk_tests {
    use super::DiskInfo;

    #[test]
    fn a_disk_without_model_or_serial_is_accepted() {
        // Exactly what the engine emits for a QEMU/virtio disk: `model`,
        // `serial` and `transport` are omitted when empty.
        let raw = r#"[{"device":"/dev/vda","size":34359738368,"rotational":false,"readonly":false,"cdrom":false}]"#;
        let disks: Vec<DiskInfo> = serde_json::from_str(raw).expect("parse engine payload");
        assert_eq!(disks.len(), 1);
        assert_eq!(disks[0].device, "/dev/vda");
        assert!(disks[0].model.is_empty());
    }
}
