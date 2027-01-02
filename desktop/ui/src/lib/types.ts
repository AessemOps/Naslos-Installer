// Types shared with the engine's NDJSON progress protocol (docs/installer-contract.md §5).

export interface DiskInfo {
  device: string;
  size: number;
  model: string;
  serial?: string;
  transport?: string;
  rotational: boolean;
  readonly: boolean;
  cdrom: boolean;
}

export interface NodeProbeResult {
  disks: DiskInfo[];
  fingerprint?: string;
}

export interface InterruptedInstall {
  nodeIp: string;
  domain: string;
  installDisk: string;
  adminUser: string;
  canResume: boolean;
}

export interface PackInfo {
  version: string;
  talosVersion: string;
  schematicId: string;
  isoUrl: string;
  isoUrls?: Record<string, string>;
  isoSha256?: string;
  embedded?: boolean;
}

export interface InstallInput {
  nodeIp: string;
  domain: string;
  installDisk: string;
  /// Move the saved state aside and re-key the node. Only set from the error
  /// screen's "Start over" action.
  reinstall: boolean;
  name: string;
  adminUser: string;
  adminPassword: string;
  addResolver: boolean;
  nodeFingerprint?: string;
  recoveryPassphrase?: string;
}

export interface EngineError {
  step?: string;
  msg: string;
  output?: string;
}

// EngineEvent is one line of the engine's newline-delimited JSON stream. A
// terminal success line has step "done"; a terminal failure sets `error`.
// `data` carries step-specific machine-readable payloads when the engine emits
// them (otpauth URI, recovery ZIP path, login URL); the UI falls back to
// scanning `msg` when it is absent.
export interface EngineEvent {
  step?: string;
  status?: 'running' | 'ok' | 'failed';
  pct?: number;
  msg?: string;
  data?: Record<string, string>;
  error?: EngineError;
}

export interface ExitPayload {
  runId: number;
  code: number | null;
  success: boolean;
}

// Every output event carries the run it belongs to; a cancelled run's late
// output must not be shown as part of the retry.
export interface OutputPayload {
  runId: number;
  line: string;
}

export interface StartedPayload {
  runId: number;
}

export interface Handoff {
  loginUrl?: string;
  otpauthUri?: string;
  secret?: string;
  zipPath?: string;
  hostsLine?: string;
  hostsApplied?: boolean;
}

export interface RunHandlers {
  onEvent: (event: EngineEvent) => void;
  onLog: (line: string) => void;
  onExit: (exit: ExitPayload) => void;
}
