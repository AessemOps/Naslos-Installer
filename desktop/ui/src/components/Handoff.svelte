<script lang="ts">
  import { onDestroy, onMount } from 'svelte';
  import QRCode from './QRCode.svelte';
  import { resolveLoginUrl } from '../lib/handoff';
  import { revealInFolder, wipeStateCredentials } from '../lib/engine';
  import { verifyTotpCode } from '../lib/totp';
  import type { Handoff } from '../lib/types';

  export let domain: string;
  export let adminUser: string;
  export let handoff: Handoff = {};
  export let onRestart: () => void;

  let copied = '';
  let copyError = '';
  let clipboardTimer: ReturnType<typeof setTimeout> | null = null;
  let totpInput = '';
  let totpVerified = false;
  let totpError = '';
  let recoverySaved = false;
  let revealError = '';
  let wiping = false;
  let wipeDone = '';
  let wipeError = '';
  let confirmWipeState = false;

  $: loginUrl = resolveLoginUrl(domain, handoff);
  $: safeToClose = totpVerified || recoverySaved;

  function onBeforeUnload(event: BeforeUnloadEvent) {
    if (!safeToClose) {
      event.preventDefault();
      event.returnValue = '';
    }
  }

  onMount(() => {
    window.addEventListener('beforeunload', onBeforeUnload);
  });

  onDestroy(() => {
    window.removeEventListener('beforeunload', onBeforeUnload);
    if (clipboardTimer) clearTimeout(clipboardTimer);
  });

  async function copy(label: string, text: string | undefined, autoClear = false) {
    if (!text) return;
    copyError = '';
    try {
      await navigator.clipboard.writeText(text);
      copied = label;
      setTimeout(() => {
        if (copied === label) copied = '';
      }, 2000);
      if (autoClear) {
        if (clipboardTimer) clearTimeout(clipboardTimer);
        clipboardTimer = setTimeout(() => {
          void navigator.clipboard.writeText('').catch(() => undefined);
          clipboardTimer = null;
        }, 60_000);
      }
    } catch {
      copied = '';
      copyError = `Could not copy ${label} to the clipboard. Select and copy it manually.`;
    }
  }

  async function checkTotp() {
    totpError = '';
    const ok = await verifyTotpCode(handoff.secret, totpInput);
    if (ok) {
      totpVerified = true;
      totpInput = '';
    } else {
      totpVerified = false;
      totpError = 'Code did not match. Check your device clock and try the current 6-digit code.';
    }
  }

  async function reveal() {
    if (!handoff.zipPath) return;
    revealError = '';
    try {
      await revealInFolder(handoff.zipPath);
    } catch (err) {
      revealError = err instanceof Error ? err.message : String(err);
    }
  }

  async function wipeLocalState() {
    wiping = true;
    wipeError = '';
    try {
      const count = await wipeStateCredentials();
      wipeDone =
        count > 0
          ? `Removed ${count} temporary credential file${count === 1 ? '' : 's'} from local state.`
          : 'No temporary credential files remained in local state.';
      confirmWipeState = false;
    } catch (err) {
      wipeError = err instanceof Error ? err.message : String(err);
    } finally {
      wiping = false;
    }
  }
</script>

<div class="space-y-6">
  <header class="text-center">
    <div class="mx-auto mb-3 flex h-12 w-12 items-center justify-center rounded-full bg-emerald-500/15 text-2xl">
      ✓
    </div>
    <h1 class="text-2xl font-semibold">Naslos is installed</h1>
    <p class="mt-1 text-sm text-slate-400">
      Sign in as <span class="font-mono">{adminUser}</span> and save your recovery archive before closing this window.
    </p>
  </header>

  {#if copyError}
    <p role="alert" class="rounded-lg border border-rose-700/60 bg-rose-950/40 p-3 text-xs text-rose-200">
      {copyError}
    </p>
  {/if}

  <section class="card space-y-2">
    <h2 class="text-sm font-semibold uppercase tracking-wide text-slate-400">First login</h2>
    <div class="flex flex-wrap items-center gap-3">
      <a class="font-mono text-blue-400 hover:underline" href={loginUrl} target="_blank" rel="noreferrer">{loginUrl}</a>
      <button class="btn-secondary" type="button" on:click={() => copy('url', loginUrl)}>
        {copied === 'url' ? 'Copied' : 'Copy'}
      </button>
    </div>
    <p class="hint">Accept the certificate warning if the local certificate is not trusted yet.</p>
    {#if handoff.hostsLine && handoff.hostsApplied === false}
      <div class="mt-3 rounded-lg border border-amber-700/50 bg-amber-950/30 p-3 space-y-2">
        <p class="text-xs text-amber-200">
          Add this line to your computer's hosts file (or local DNS) so <span class="font-mono">{domain}</span> resolves:
        </p>
        <div class="flex flex-wrap items-center gap-2">
          <code class="rounded bg-slate-950 px-2 py-1 text-xs text-slate-200">{handoff.hostsLine}</code>
          <button class="btn-secondary text-xs" type="button" on:click={() => copy('hosts line', handoff.hostsLine)}>
            {copied === 'hosts line' ? 'Copied' : 'Copy line'}
          </button>
        </div>
      </div>
    {/if}
  </section>

  <section class="card space-y-4">
    <h2 class="text-sm font-semibold uppercase tracking-wide text-slate-400">Two-factor</h2>
    <div class="flex flex-col items-center gap-4 sm:flex-row sm:items-start">
      <QRCode value={handoff.otpauthUri ?? ''} />
      <div class="flex-1 space-y-3">
        <p class="text-sm text-slate-300">
          Scan the QR with an authenticator app, or add this secret manually.
        </p>
        <div class="rounded-lg border border-slate-800 bg-slate-950/60 p-3">
          <p class="hint mb-1">Base32 secret</p>
          <p class="break-all font-mono text-lg tracking-wider text-emerald-300">
            {handoff.secret ?? '—'}
          </p>
        </div>
        <div class="flex flex-wrap items-center gap-2">
          <button class="btn-secondary" type="button" on:click={() => copy('secret', handoff.secret, true)}>
            {copied === 'secret' ? 'Copied (clears in 60s)' : 'Copy secret'}
          </button>
        </div>
        <p class="hint">
          This device is enrolled during install; the portal will ask for a code on first sign-in.
        </p>

        {#if handoff.secret}
          <div class="rounded-lg border border-slate-800 bg-slate-950/50 p-3 space-y-2">
            <label class="label" for="verify-totp">Verify 2FA setup (enter 6-digit code)</label>
            {#if totpVerified}
              <p class="text-xs font-medium text-emerald-400" role="status">
                ✓ Authenticator verified.
              </p>
            {:else}
              <div class="flex gap-2">
                <input
                  id="verify-totp"
                  class="field font-mono max-w-[160px]"
                  inputmode="numeric"
                  maxlength="6"
                  placeholder="123456"
                  bind:value={totpInput}
                  aria-invalid={totpError ? 'true' : undefined}
                />
                <button class="btn-secondary" type="button" on:click={checkTotp} disabled={totpInput.trim().length < 6}>
                  Verify
                </button>
              </div>
              {#if totpError}
                <p role="alert" class="text-xs text-rose-400">{totpError}</p>
              {/if}
            {/if}
          </div>
        {/if}
      </div>
    </div>
  </section>

  <section class="card space-y-3">
    <h2 class="text-sm font-semibold uppercase tracking-wide text-slate-400">Recovery archive</h2>
    {#if handoff.zipPath}
      <p class="break-all font-mono text-sm text-slate-200">{handoff.zipPath}</p>
      <div class="flex flex-wrap gap-2">
        <button class="btn-secondary" type="button" on:click={() => copy('zip', handoff.zipPath)}>
          {copied === 'zip' ? 'Copied' : 'Copy path'}
        </button>
        <button class="btn-secondary" type="button" on:click={reveal}>
          Reveal in Folder
        </button>
      </div>
      {#if revealError}
        <p role="alert" class="text-xs text-rose-400">{revealError}</p>
      {/if}
    {:else}
      <p class="hint">The recovery archive path will appear here once the engine writes it.</p>
    {/if}

    <p class="rounded-lg border border-amber-700/50 bg-amber-950/40 p-3 text-xs text-amber-200">
      The archive holds the Talos and Kubernetes credentials and the secrets bundle — a master credential.
      Store it offline. <span class="font-semibold">Never</span> share it, and note that
      <span class="font-mono">/var/lib/naslos/buddy-identity.json</span> on the node is the backup
      KEK: losing it makes every stored backup unreadable.
    </p>

    <label class="flex items-center gap-2 text-xs text-slate-300">
      <input class="h-4 w-4 rounded border-slate-600 bg-slate-900" type="checkbox" bind:checked={recoverySaved} />
      I have verified or saved my recovery archive and 2FA code.
    </label>

    <div class="border-t border-slate-800 pt-3">
      {#if wipeDone}
        <p class="text-xs text-emerald-400" role="status">{wipeDone}</p>
      {:else if !confirmWipeState}
        <button
          class="btn-secondary text-xs"
          type="button"
          disabled={!recoverySaved}
          on:click={() => (confirmWipeState = true)}
        >
          Wipe temporary local credentials
        </button>
        <p class="hint mt-1">
          Optional: removes plaintext talosconfig/kubeconfig copies from this computer's temporary state folder after you save the archive.
        </p>
      {:else}
        <div class="flex flex-wrap items-center gap-2">
          <span class="text-xs text-amber-300">Remove temporary credentials from local state?</span>
          <button class="btn-danger text-xs" type="button" disabled={wiping} on:click={wipeLocalState}>
            {wiping ? 'Wiping…' : 'Confirm wipe'}
          </button>
          <button class="btn-secondary text-xs" type="button" on:click={() => (confirmWipeState = false)}>
            Cancel
          </button>
        </div>
      {/if}
      {#if wipeError}
        <p role="alert" class="mt-1 text-xs text-rose-400">{wipeError}</p>
      {/if}
    </div>
  </section>

  <div class="flex justify-center">
    <button class="btn-secondary" type="button" on:click={onRestart}>Install another node</button>
  </div>
</div>
