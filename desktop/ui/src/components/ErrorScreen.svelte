<script lang="ts">
  import { validatePassword } from '../lib/validate';

  export let step = '';
  export let message = '';
  export let output = '';
  export let logLines: string[] = [];
  export let canResume = false;
  export let needsPassword = false;
  export let onRetry: (password?: string) => void;
  export let onBack: () => void;
  /// Offered only when the failure is the stale-state dead end.
  export let onStartOver: (() => void) | undefined = undefined;

  let retryPassword = '';
  let pwTouched = false;
  let copiedLogs = false;

  $: passwordError = needsPassword ? validatePassword(retryPassword) : null;

  function redactLine(line: string): string {
    return line
      .replace(/otpauth:\/\/[^\s'"]+/gi, 'otpauth://[REDACTED]')
      .replace(/(secret|password|token)["']?\s*[:=]\s*["']?[^\s"',}]+/gi, '$1=[REDACTED]');
  }

  async function copySupportBundle() {
    const bundle = [
      `Step: ${step || 'unknown'}`,
      `Error: ${redactLine(message)}`,
      output ? `Detail:\n${redactLine(output)}` : '',
      logLines.length ? `Logs:\n${logLines.map(redactLine).join('\n')}` : '',
    ]
      .filter(Boolean)
      .join('\n\n');
    try {
      await navigator.clipboard.writeText(bundle);
      copiedLogs = true;
      setTimeout(() => (copiedLogs = false), 2000);
    } catch {
      copiedLogs = false;
    }
  }

  function submitRetry() {
    if (needsPassword) {
      pwTouched = true;
      if (passwordError) return;
      const pw = retryPassword;
      retryPassword = '';
      pwTouched = false;
      onRetry(pw);
      return;
    }
    onRetry();
  }
</script>

<div class="space-y-6">
  <header class="text-center">
    <div class="mx-auto mb-3 flex h-12 w-12 items-center justify-center rounded-full bg-rose-500/15 text-2xl">
      ✕
    </div>
    <h1 class="text-2xl font-semibold">Install failed</h1>
    <p class="mt-1 text-sm text-slate-400">
      {#if step}The <span class="font-mono text-slate-300">{step}</span> step failed.{/if}
    </p>
  </header>

  <section class="card space-y-3" role="alert">
    <p class="text-sm text-rose-200">{message}</p>
    {#if output}
      <pre class="max-h-48 overflow-auto rounded-lg border border-slate-800 bg-slate-950/80 p-3 font-mono text-xs text-slate-400">{output}</pre>
    {/if}
    {#if logLines.length > 0}
      <details class="rounded-lg border border-slate-800 bg-slate-950/60 p-3">
        <summary class="cursor-pointer text-xs font-medium text-slate-300">
          Install log ({logLines.length} lines)
        </summary>
        <pre class="mt-2 max-h-48 overflow-auto font-mono text-[11px] text-slate-400">{logLines.map(redactLine).join('\n')}</pre>
      </details>
    {/if}
    <div class="flex justify-end">
      <button class="btn-secondary text-xs" type="button" on:click={copySupportBundle}>
        {copiedLogs ? 'Copied support bundle' : 'Copy support bundle'}
      </button>
    </div>
    <p class="hint">
      {#if onStartOver}
        The saved state says this node is installed, but the node is in maintenance, so it cannot be
        resumed. <span class="font-medium text-slate-300">Start over</span> moves the old state into a
        timestamped backup and reinstalls; the install disk is erased.
      {:else if canResume}
        The install is resumable: the engine keeps its state and never regenerates the Talos PKI for an
        already-installed node. Fix the problem and retry.
      {:else}
        The install stopped before the node was configured. Fix the problem and retry from the beginning.
      {/if}
    </p>

    {#if needsPassword && !onStartOver}
      <div class="pt-1">
        <label class="label" for="retry-password">Re-enter administrator password to retry</label>
        <input
          id="retry-password"
          class="field"
          type="password"
          autocomplete="new-password"
          aria-invalid={pwTouched && passwordError ? 'true' : undefined}
          bind:value={retryPassword}
          on:blur={() => (pwTouched = true)}
        />
        {#if pwTouched && passwordError}
          <p class="mt-1 text-xs text-rose-400">{passwordError}</p>
        {:else}
          <p class="hint mt-1">The password is cleared from memory after each launch for security.</p>
        {/if}
      </div>
    {/if}
  </section>

  <div class="flex justify-center gap-3">
    <button class="btn-secondary" type="button" on:click={onBack}>Back</button>
    {#if onStartOver}
      <button class="btn-secondary" type="button" on:click={onStartOver}>Start over</button>
    {/if}
    <button class="btn-primary" type="button" on:click={submitRetry} disabled={needsPassword && !!passwordError}>
      {canResume ? 'Resume' : 'Retry'}
    </button>
  </div>
</div>
