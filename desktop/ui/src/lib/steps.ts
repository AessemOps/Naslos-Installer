import type { InstallInput, PackInfo } from './types';

// Step ids are the stable part of the progress protocol
// (docs/installer-contract.md §5); the labels mirror the milestones in §6 of
// the desktop-installer plan.
export const STEP_LABELS: Record<string, string> = {
  config: 'Validate inputs',
  state: 'Prepare the saved state',
  pack: 'Verify install pack',
  preflight: 'Check the node',
  'machine-config': 'Generate machine config',
  'talos-config': 'Generate Talos config',
  'talos-install': 'Install Talos',
  bootstrap: 'Bootstrap the cluster',
  kubeconfig: 'Fetch kubeconfig',
  cni: 'Wait for the network (Cilium)',
  storage: 'Install cluster storage',
  'cert-manager': 'Install the certificate stack',
  helm: 'Deploy Naslos',
  admin: 'Create the administrator',
  totp: 'Set up two-factor',
  resolver: 'Add the local name',
  archive: 'Write the recovery ZIP',
  done: 'Finished',
};

// STEP_ORDER is the display order in the stepper. Unknown steps are appended.
export const STEP_ORDER: string[] = [
  'config',
  'pack',
  'state',
  'preflight',
  'machine-config',
  'talos-config',
  'talos-install',
  'bootstrap',
  'kubeconfig',
  'cni',
  'storage',
  'cert-manager',
  'helm',
  'admin',
  'totp',
  'resolver',
  'archive',
];

export function stepLabel(step: string | undefined): string {
  if (!step) return '';
  return STEP_LABELS[step] ?? step;
}

// shortName mirrors config.Input.ShortName: the explicit name, else the first
// label of the domain, lowercased and capped at 15 chars (NetBIOS).
export function shortName(name: string, domain: string): string {
  if (name) return name;
  const first = domain.toLowerCase().split('.')[0] ?? '';
  return first.slice(0, 15);
}

export function autheliaURL(domain: string): string {
  return `https://${domain.toLowerCase()}/authelia`;
}

// Steps at or after talos-config mean a persisted Talos PKI exists in state.json
// and a subsequent failure can safely retry with --resume.
export const RESUMABLE_STEPS = new Set<string>([
  'talos-config',
  'talos-install',
  'bootstrap',
  'kubeconfig',
  'cni',
  'storage',
  'cert-manager',
  'helm',
  'admin',
  'totp',
  'resolver',
  'archive',
  'done',
]);

// Steps after admin creation no longer need the administrator password on resume.
export const POST_ADMIN_STEPS = new Set<string>(['totp', 'resolver', 'archive', 'done']);

// defaultDomain is the placeholder the form starts with.
export const DEFAULT_DOMAIN = 'naslos.local';

// FALLBACK_PACK_INFO is used only in browser preview mode or if the sidecar's
// `--pack-info` query fails. In the desktop app, `pack_info` reads the actual
// embedded pack metadata from the engine binary.
export const FALLBACK_PACK_INFO: PackInfo = {
  version: 'dev',
  talosVersion: 'v1.14.1',
  schematicId: '4dd8e3a8b6203d3c14f049da8db4d3bb0d6d3e70c5e89dfcc1e709e81914f63c',
  isoUrl:
    'https://factory.talos.dev/image/4dd8e3a8b6203d3c14f049da8db4d3bb0d6d3e70c5e89dfcc1e709e81914f63c/v1.14.1/metal-amd64.iso',
  embedded: false,
};

export const ISO_URL = FALLBACK_PACK_INFO.isoUrl;

export function safeIsoUrl(info: PackInfo): string {
  return info.isoUrl && info.isoUrl.startsWith('https://')
    ? info.isoUrl
    : FALLBACK_PACK_INFO.isoUrl;
}

export function emptyInput(): InstallInput {
  return {
    nodeIp: '',
    domain: DEFAULT_DOMAIN,
    name: '',
    installDisk: '',
    reinstall: false,
    adminUser: 'admin',
    adminPassword: '',
    addResolver: false,
    nodeFingerprint: '',
    recoveryPassphrase: '',
  };
}
