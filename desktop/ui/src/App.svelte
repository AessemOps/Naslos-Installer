<script lang="ts">
  import { onDestroy, onMount } from 'svelte';
  import Stepper from './components/Stepper.svelte';
  import LogPane from './components/LogPane.svelte';
  import HandoffScreen from './components/Handoff.svelte';
  import ErrorScreen from './components/ErrorScreen.svelte';
  import {
    emptyInput,
    shortName,
    autheliaURL,
    FALLBACK_PACK_INFO,
    POST_ADMIN_STEPS,
    RESUMABLE_STEPS,
    safeIsoUrl,
    stepLabel,
  } from './lib/steps';
  import { isIPv4, validate } from './lib/validate';
  import {
    checkInterruptedInstall,
    getPackInfo,
    isTauri,
    probeNode,
    runInstall,
  } from './lib/engine';
  import { mergeHandoff, secretFromURI } from './lib/handoff';
  import { isResumeSuggestedFailure, isStaleStateFailure } from './lib/failure';
  import type {
    DiskInfo,
    EngineEvent,
    ExitPayload,
    Handoff,
    InstallInput,
    InterruptedInstall,
    PackInfo,
  } from './lib/types';

  type Phase = 'form' | 'confirm' | 'progress' | 'handoff' | 'error';
  type StepState = 'running' | 'ok' | 'failed';

  const demo = !isTauri();

  let input: InstallInput = emptyInput();
  let packInfo: PackInfo = FALLBACK_PACK_INFO;
  let interrupted: InterruptedInstall | null = null;
  let phase: Phase = 'form';
  let touched = false;
  let touchedFields: Record<string, boolean> = {};
  let confirmPassword = '';
  let showPassword = false;
  let wipeConfirmed = false;
  let fingerprintConfirmed = true;
  let detectedFingerprint = '';
  let detecting = false;
  let detectError = '';
  let diskOptions: DiskInfo[] = [];
  let currentStep = '';
  let pct = 0;
  let elapsedSec = 0;
  let elapsedTimer: ReturnType<typeof setInterval> | null = null;
  let stepStatus: Record<string, StepState> = {};
  let logLines: string[] = [];
  let handoff: Handoff = {};
  let failure: { step: string; msg: string; output?: string } | null = null;
  let cancel: (() => void) | null = null;
  let talosConfigDone = false;
  let adminDone = false;
  let lastInstallDisk = input.installDisk;
  let lastNodeIp = input.nodeIp;

  function markTouched(field: string) {
    touchedFields = { ...touchedFields, [field]: true };
  }
  function fieldTouched(field: string): boolean {
    return touched || !!touchedFields[field];
  }
  function formatElapsed(total: number): string {
    const m = Math.floor(total / 60);
    const s = total % 60;
    return `${String(m).padStart(2, '0')}:${String(s).padStart(2, '0')}`;
  }
  function diskLabel(disk: DiskInfo): string {
    const gib = (disk.size / 1024 ** 3).toFixed(0);
    const kind = disk.rotational ? 'HDD' : 'SSD';
    const parts = [`${disk.device} — ${gib} GiB`, kind];
    if (disk.transport) parts.push(disk.transport.toUpperCase());
    if (disk.model) parts.push(disk.model);
    if (disk.serial) parts.push(`S/N ${disk.serial}`);
    return parts.join(' · ');
  }
  function stopTimer() {
    if (elapsedTimer) {
      clearInterval(elapsedTimer);
      elapsedTimer = null;
    }
  }

  $: if (input.installDisk !== lastInstallDisk) {
    lastInstallDisk = input.installDisk;
    wipeConfirmed = false;
  }
  $: if (input.nodeIp !== lastNodeIp) {
    lastNodeIp = input.nodeIp;
    talosConfigDone = false;
    adminDone = false;
    detectedFingerprint = '';
    input.nodeFingerprint = '';
  }

  $: errors = validate(input);
  $: confirmPasswordError =
    input.adminPassword && confirmPassword !== input.adminPassword
      ? 'Passwords do not match.'
      : null;
  $: invalid = Object.keys(errors).length > 0 || !!confirmPasswordError;
  $: derivedName = shortName(input.name, input.domain);
  $: loginUrl = autheliaURL(input.domain);
  $: isoUrl = safeIsoUrl(packInfo);
  $: canResume =
    !isStaleStateFailure(failure) && (talosConfigDone || isResumeSuggestedFailure(failure));
  $: retryNeedsPassword = !(canResume && adminDone) && !input.adminPassword;

  onMount(() => {
    void getPackInfo()
      .then((info) => {
        packInfo = info;
      })
      .catch(() => undefined);
    void checkInterruptedInstall()
      .then((found) => {
        interrupted = found;
      })
      .catch(() => undefined);
  });

  function applyInterrupted() {
    if (!interrupted) return;
    input = {
      ...input,
      nodeIp: interrupted.nodeIp,
      domain: interrupted.domain,
      adminUser: interrupted.adminUser,
    };
    talosConfigDone = interrupted.canResume;
    interrupted = null;
  }

  async function detectDisks() {
    detectError = '';
    if (!isIPv4(input.nodeIp)) {
      detectError = 'Enter the node IP first.';
      return;
    }
    detecting = true;
    try {
      const probe = await probeNode(input.nodeIp);
      diskOptions = probe.disks.filter((d) => !d.readonly && !d.cdrom);
      if (probe.fingerprint) {
        detectedFingerprint = probe.fingerprint;
        input.nodeFingerprint = probe.fingerprint;
        fingerprintConfirmed = false;
      }
      if (!diskOptions.length) detectError = 'The node reported no usable disks.';
      else if (!diskOptions.some((d) => d.device === input.installDisk)) {
        input.installDisk = diskOptions[0].device;
      }
    } catch (error) {
      detectError = error instanceof Error ? error.message : String(error);
    } finally {
      detecting = false;
    }
  }

  function pushLog(line: string) {
    if (!line) return;
    logLines = [...logLines, line];
  }

  let completed = false;

  function handleEvent(event: EngineEvent) {
    if (event.error) {
      stopTimer();
      if (event.error.step) stepStatus = { ...stepStatus, [event.error.step]: 'failed' };
      failure = {
        step: event.error.step ?? currentStep,
        msg: event.error.msg,
        output: event.error.output,
      };
      phase = 'error';
      return;
    }
    if (event.step) {
      currentStep = event.step;
      if (typeof event.pct === 'number') pct = event.pct;
      if (RESUMABLE_STEPS.has(event.step)) talosConfigDone = true;
      if (
        POST_ADMIN_STEPS.has(event.step) ||
        (event.step === 'admin' && (event.pct ?? 0) >= 91)
      ) {
        adminDone = true;
      }
      if (event.step !== 'done') {
        stepStatus = { ...stepStatus, [event.step]: event.status === 'ok' ? 'ok' : 'running' };
      }
    }
    handoff = mergeHandoff(handoff, event);
    if (event.msg) pushLog(event.msg);
    if (event.step === 'done') {
      stopTimer();
      completed = true;
      handoff = { ...handoff, secret: handoff.secret ?? secretFromURI(handoff.otpauthUri) };
      stepStatus = Object.fromEntries(
        Object.keys(stepStatus).map((key) => [key, 'ok' as StepState]),
      );
      pct = 100;
      phase = 'handoff';
    }
  }

  function handleExit(exit: ExitPayload) {
    stopTimer();
    cancel = null;
    if (exit.success && !completed && phase === 'progress') {
      // The engine exited 0 without a `done` line, so the install is not
      // necessarily complete (and the handoff never arrived). Do not show a
      // success screen.
      failure = {
        step: currentStep,
        msg: 'The installer finished without reporting completion. Check the log; the node may need a resume.',
      };
      phase = 'error';
      return;
    }
    if (!exit.success && phase !== 'error' && phase !== 'handoff') {
      failure = failure ?? {
        step: currentStep,
        msg: `The installer exited with code ${exit.code ?? 'unknown'}.`,
      };
      phase = 'error';
    }
  }

  // review validates the form and moves to the confirmation screen; the install
  // itself only starts from there (start()).
  function review() {
    touched = true;
    if (invalid) return;
    wipeConfirmed = false;
    phase = 'confirm';
  }

  async function start(resume = false, passwordOverride?: string) {
    touched = true;
    const password = passwordOverride ?? input.adminPassword;
    const launchInput: InstallInput = {
      ...input,
      name: input.name || derivedName,
      adminPassword: password,
      reinstall: resume ? false : input.reinstall,
    };
    const launchErrors = validate(launchInput);
    if (resume && adminDone && !password) {
      delete launchErrors.adminPassword;
    }
    if (Object.keys(launchErrors).length > 0) return;

    // Clear reinstall once an attempt starts so a mid-way failure retry never
    // re-runs --reinstall and overwrites the newly created Talos PKI.
    if (input.reinstall) {
      input = { ...input, reinstall: false };
    }
    phase = 'progress';
    currentStep = '';
    pct = 0;
    elapsedSec = 0;
    stopTimer();
    elapsedTimer = setInterval(() => {
      elapsedSec += 1;
    }, 1000);
    stepStatus = {};
    logLines = [];
    handoff = {};
    failure = null;
    completed = false;
    try {
      cancel = await runInstall(
        launchInput,
        { onEvent: handleEvent, onLog: pushLog, onExit: handleExit },
        resume,
      );
      // Drop the plaintext password & recovery passphrase from Svelte state immediately after launch.
      input = { ...input, adminPassword: '', recoveryPassphrase: '', reinstall: false };
      confirmPassword = '';
      launchInput.adminPassword = '';
      launchInput.recoveryPassphrase = '';
    } catch (error) {
      stopTimer();
      launchInput.adminPassword = '';
      launchInput.recoveryPassphrase = '';
      failure = {
        step: 'engine',
        msg: error instanceof Error ? error.message : String(error),
      };
      phase = 'error';
    }
  }

  function requestCancel() {
    stopTimer();
    if (cancel) cancel();
    cancel = null;
    phase = 'error';
    failure = { step: currentStep, msg: 'Install cancelled.' };
  }

  function goBackToForm() {
    wipeConfirmed = false;
    input = { ...input, reinstall: false };
    phase = 'form';
  }

  function startOver() {
    // The engine moves the old state into a timestamped backup; nothing is
    // deleted. Return to confirmation (or the form if the password was cleared
    // after the prior launch) so this stays deliberate.
    wipeConfirmed = false;
    talosConfigDone = false;
    adminDone = false;
    input = { ...input, reinstall: true };
    failure = null;
    phase = input.adminPassword ? 'confirm' : 'form';
  }

  function restart() {
    stopTimer();
    input = emptyInput();
    touched = false;
    touchedFields = {};
    confirmPassword = '';
    showPassword = false;
    detectedFingerprint = '';
    fingerprintConfirmed = true;
    wipeConfirmed = false;
    talosConfigDone = false;
    adminDone = false;
    phase = 'form';
    currentStep = '';
    pct = 0;
    elapsedSec = 0;
    stepStatus = {};
    logLines = [];
    handoff = {};
    failure = null;
    cancel = null;
  }

  onDestroy(() => {
    stopTimer();
    if (cancel) cancel();
  });
</script>

<div class="flex min-h-full flex-col">
  <header class="flex items-center justify-between border-b border-slate-800 px-6 py-4">
    <div class="flex items-center gap-3">
      <div class="flex h-8 w-8 items-center justify-center rounded-lg bg-sky-500 font-bold text-slate-950">
        N
      </div>
      <div>
        <p class="text-sm font-semibold">Naslos Installer</p>
        <p class="text-xs text-slate-500">Provision the Naslos node from the Talos ISO</p>
      </div>
    </div>
    {#if demo}
      <span class="rounded-full border border-amber-700/60 bg-amber-950/50 px-3 py-1 text-xs text-amber-300">
        Browser preview — simulated engine
      </span>
    {/if}
  </header>

  <main class="flex flex-1 items-start justify-center p-6">
    <div class="w-full {phase === 'progress' ? 'max-w-5xl' : 'max-w-2xl'}">
      {#if phase === 'form'}
        <form class="card space-y-5" on:submit|preventDefault={review}>
          <div>
            <h1 class="text-xl font-semibold">Install Naslos</h1>
            <p class="mt-1 text-sm text-slate-400">
              Boot the target machine from the Talos {packInfo.talosVersion} ISO, then enter its details.
            </p>
          </div>

          {#if interrupted}
            <div class="flex flex-wrap items-center justify-between gap-2 rounded-lg border border-blue-700/60 bg-blue-950/40 p-3 text-xs text-blue-200">
              <span>
                An interrupted install was found for <span class="font-mono">{interrupted.nodeIp}</span>
                (<span class="font-mono">{interrupted.domain}</span>).
              </span>
              <button class="btn-secondary text-xs" type="button" on:click={applyInterrupted}>
                Load saved details
              </button>
            </div>
          {/if}

          {#if input.reinstall}
            <p class="rounded-lg border border-amber-800/60 bg-amber-950/40 p-3 text-xs text-amber-200">
              Start over is active: the saved install state will be moved to a timestamped backup and a
              new Talos PKI will be generated once you confirm.
            </p>
          {/if}

          <div class="grid gap-4 sm:grid-cols-2">
            <div class="sm:col-span-2">
              <label class="label" for="node-ip">Node IPv4 address</label>
              <input
                id="node-ip"
                class="field font-mono"
                placeholder="192.168.1.50"
                autocomplete="off"
                aria-invalid={fieldTouched('nodeIp') && errors.nodeIp ? 'true' : undefined}
                bind:value={input.nodeIp}
                on:blur={() => markTouched('nodeIp')}
              />
              {#if fieldTouched('nodeIp') && errors.nodeIp}<p class="mt-1 text-xs text-rose-400">{errors.nodeIp}</p>{/if}
            </div>

            <div>
              <label class="label" for="domain">Local domain</label>
              <input
                id="domain"
                class="field font-mono"
                aria-invalid={fieldTouched('domain') && errors.domain ? 'true' : undefined}
                bind:value={input.domain}
                on:blur={() => markTouched('domain')}
              />
              {#if fieldTouched('domain') && errors.domain}<p class="mt-1 text-xs text-rose-400">{errors.domain}</p>{/if}
            </div>

            <div>
              <label class="label" for="name">Advertised name <span class="text-slate-500">(optional)</span></label>
              <input
                id="name"
                class="field font-mono"
                placeholder={derivedName}
                aria-invalid={fieldTouched('name') && errors.name ? 'true' : undefined}
                bind:value={input.name}
                on:blur={() => markTouched('name')}
              />
              {#if fieldTouched('name') && errors.name}<p class="mt-1 text-xs text-rose-400">{errors.name}</p>{/if}
            </div>

            <div>
              <label class="label" for="install-disk">Install disk</label>
              <div class="flex gap-2">
                <input
                  id="install-disk"
                  class="field font-mono"
                  placeholder="/dev/vda"
                  autocomplete="off"
                  aria-invalid={fieldTouched('installDisk') && errors.installDisk ? 'true' : undefined}
                  bind:value={input.installDisk}
                  on:blur={() => markTouched('installDisk')}
                />
                <button class="btn-secondary whitespace-nowrap" type="button" on:click={detectDisks} disabled={detecting}>
                  {detecting ? 'Detecting…' : 'Detect'}
                </button>
              </div>
              {#if diskOptions.length}
                <select class="field mt-2 font-mono text-xs" bind:value={input.installDisk}>
                  {#each diskOptions as disk}
                    <option value={disk.device}>{diskLabel(disk)}</option>
                  {/each}
                </select>
              {/if}
              {#if detectError}<p class="mt-1 text-xs text-rose-400">{detectError}</p>{/if}
              {#if fieldTouched('installDisk') && errors.installDisk}
                <p class="mt-1 text-xs text-rose-400">{errors.installDisk}</p>
              {:else}
                <p class="hint mt-1">
                  The whole disk Talos is written to. Check it on the node; it is never inferred.
                </p>
              {/if}
            </div>

            <div>
              <label class="label" for="admin-user">Administrator username</label>
              <input
                id="admin-user"
                class="field font-mono"
                autocomplete="off"
                aria-invalid={fieldTouched('adminUser') && errors.adminUser ? 'true' : undefined}
                bind:value={input.adminUser}
                on:blur={() => markTouched('adminUser')}
              />
              {#if fieldTouched('adminUser') && errors.adminUser}<p class="mt-1 text-xs text-rose-400">{errors.adminUser}</p>{/if}
            </div>

            <div>
              <label class="label" for="admin-password">Administrator password</label>
              <div class="flex gap-2">
                {#if showPassword}
                  <input
                    id="admin-password"
                    class="field"
                    type="text"
                    autocomplete="new-password"
                    aria-invalid={fieldTouched('adminPassword') && errors.adminPassword ? 'true' : undefined}
                    bind:value={input.adminPassword}
                    on:blur={() => markTouched('adminPassword')}
                  />
                {:else}
                  <input
                    id="admin-password"
                    class="field"
                    type="password"
                    autocomplete="new-password"
                    aria-invalid={fieldTouched('adminPassword') && errors.adminPassword ? 'true' : undefined}
                    bind:value={input.adminPassword}
                    on:blur={() => markTouched('adminPassword')}
                  />
                {/if}
                <button
                  class="btn-secondary whitespace-nowrap text-xs"
                  type="button"
                  on:click={() => (showPassword = !showPassword)}
                >
                  {showPassword ? 'Hide' : 'Show'}
                </button>
              </div>
              {#if fieldTouched('adminPassword') && errors.adminPassword}
                <p class="mt-1 text-xs text-rose-400">{errors.adminPassword}</p>
              {:else}
                <p class="hint mt-1">≥8 chars with upper, lower and a digit.</p>
              {/if}
            </div>

            <div>
              <label class="label" for="confirm-password">Confirm password</label>
              {#if showPassword}
                <input
                  id="confirm-password"
                  class="field"
                  type="text"
                  autocomplete="new-password"
                  aria-invalid={fieldTouched('confirmPassword') && confirmPasswordError ? 'true' : undefined}
                  bind:value={confirmPassword}
                  on:blur={() => markTouched('confirmPassword')}
                />
              {:else}
                <input
                  id="confirm-password"
                  class="field"
                  type="password"
                  autocomplete="new-password"
                  aria-invalid={fieldTouched('confirmPassword') && confirmPasswordError ? 'true' : undefined}
                  bind:value={confirmPassword}
                  on:blur={() => markTouched('confirmPassword')}
                />
              {/if}
              {#if fieldTouched('confirmPassword') && confirmPasswordError}
                <p class="mt-1 text-xs text-rose-400">{confirmPasswordError}</p>
              {/if}
            </div>

            <div class="sm:col-span-2">
              <label class="label" for="recovery-passphrase">
                Recovery archive passphrase <span class="text-slate-500">(optional — encrypts recovery ZIP with AES-256-GCM)</span>
              </label>
              <input
                id="recovery-passphrase"
                class="field"
                type="password"
                autocomplete="new-password"
                placeholder="Leave blank for standard ZIP"
                bind:value={input.recoveryPassphrase}
              />
            </div>
          </div>

          <label class="flex items-center gap-2 text-sm text-slate-300">
            <input class="h-4 w-4 rounded border-slate-600 bg-slate-900" type="checkbox" bind:checked={input.addResolver} />
            Add <span class="font-mono">{input.domain || 'the domain'}</span> to this computer's hosts file
          </label>

          <div class="flex justify-end">
            <button class="btn-primary" type="submit" disabled={touched && invalid}>Continue</button>
          </div>
        </form>
      {:else if phase === 'confirm'}
        <div class="card space-y-5">
          <div>
            <h1 class="text-xl font-semibold">Confirm the install</h1>
            <p class="mt-1 text-sm text-slate-400">
              This writes the Talos image to the node's disk. Make sure the machine is freshly booted
              from the Talos ISO and has nothing to keep.
            </p>
          </div>

          <dl class="grid gap-3 text-sm sm:grid-cols-2">
            <div><dt class="hint">Node</dt><dd class="font-mono">{input.nodeIp}</dd></div>
            <div><dt class="hint">Install disk</dt><dd class="font-mono">{input.installDisk}</dd></div>
            <div><dt class="hint">Domain</dt><dd class="font-mono">{input.domain}</dd></div>
            <div><dt class="hint">Advertised name</dt><dd class="font-mono">{input.name || derivedName}</dd></div>
            <div><dt class="hint">Administrator</dt><dd class="font-mono">{input.adminUser}</dd></div>
            <div><dt class="hint">First login</dt><dd class="font-mono text-sky-400">{loginUrl}</dd></div>
            <div><dt class="hint">Hosts entry</dt><dd>{input.addResolver ? 'yes (best effort)' : 'no'}</dd></div>
          </dl>

          {#if interrupted}
            <div class="flex flex-wrap items-center justify-between gap-2 rounded-lg border border-blue-700/60 bg-blue-950/40 p-3 text-xs text-blue-200">
              <span>
                An interrupted install was found for <span class="font-mono">{interrupted.nodeIp}</span>
                (<span class="font-mono">{interrupted.domain}</span>).
              </span>
              <button class="btn-secondary text-xs" type="button" on:click={applyInterrupted}>
                Load saved details
              </button>
            </div>
          {/if}

          {#if input.reinstall}
            <p class="rounded-lg border border-amber-800/60 bg-amber-950/40 p-3 text-xs text-amber-200">
              The saved install state will be moved to a timestamped backup and a new Talos PKI will be
              generated for this node.
            </p>
          {/if}
          <p class="rounded-lg border border-rose-800/60 bg-rose-950/40 p-3 text-xs text-rose-200">
            The node's install disk (<span class="font-mono">{input.installDisk}</span>) is overwritten.
            The engine refuses to re-key an already-installed node, but there is no undo for its existing data.
          </p>

          {#if detectedFingerprint}
            <div class="rounded-lg border border-blue-800/60 bg-blue-950/30 p-3 space-y-2">
              <p class="text-xs font-medium text-blue-200">
                Node maintenance TLS fingerprint (:50000) — pinned before applying secrets:
              </p>
              <p class="break-all font-mono text-[11px] text-slate-300">{detectedFingerprint}</p>
              <label class="flex items-start gap-2 text-xs text-blue-100">
                <input
                  class="mt-0.5 h-4 w-4 rounded border-blue-700 bg-slate-900"
                  type="checkbox"
                  bind:checked={fingerprintConfirmed}
                />
                <span>I confirm this is the target node on my local network.</span>
              </label>
            </div>
          {/if}

          <label class="flex items-start gap-2 text-sm text-rose-200">
            <input class="mt-0.5 h-4 w-4 rounded border-rose-700 bg-slate-900" type="checkbox" bind:checked={wipeConfirmed} />
            <span>I have checked that <span class="font-mono">{input.installDisk}</span> is the intended disk and will be erased.</span>
          </label>

          <div class="hint space-y-1">
            <p>
              Need the image?
              <a class="text-blue-400 hover:underline" href={isoUrl} target="_blank" rel="noreferrer">
                Download the Talos {packInfo.talosVersion} ISO
              </a>.
            </p>
            {#if packInfo.isoSha256}
              <p class="break-all font-mono text-[11px] text-slate-500">
                SHA-256: {packInfo.isoSha256}
              </p>
            {/if}
          </div>

          <div class="flex justify-between">
            <button class="btn-secondary" type="button" on:click={goBackToForm}>Back</button>
            <button
              class="btn-primary"
              type="button"
              on:click={() => start()}
              disabled={!wipeConfirmed || (!!detectedFingerprint && !fingerprintConfirmed)}
            >
              Start install
            </button>
          </div>
        </div>
      {:else if phase === 'progress'}
        <div class="grid gap-6 lg:grid-cols-[280px_1fr]">
          <aside class="card h-fit">
            <h2 class="mb-3 text-sm font-semibold uppercase tracking-wide text-slate-400">Steps</h2>
            <Stepper {currentStep} status={stepStatus} />
          </aside>
          <section class="space-y-4">
            <div class="card space-y-3">
              <div class="flex items-baseline justify-between gap-2">
                <p class="text-lg font-medium" aria-live="polite">
                  {currentStep ? stepLabel(currentStep) : 'Starting…'}
                </p>
                <p class="font-mono text-sm text-slate-400">
                  {formatElapsed(elapsedSec)} · {pct}%
                </p>
              </div>
              <div
                class="h-2 overflow-hidden rounded-full bg-slate-800"
                role="progressbar"
                aria-valuenow={pct}
                aria-valuemin={0}
                aria-valuemax={100}
                aria-label="Install progress"
              >
                <div class="h-full rounded-full bg-blue-600 transition-all" style="width: {pct}%"></div>
              </div>
              <LogPane lines={logLines} />
            </div>
            <div class="flex justify-end">
              <button class="btn-danger" type="button" on:click={requestCancel}>Cancel</button>
            </div>
          </section>
        </div>
      {:else if phase === 'handoff'}
        <HandoffScreen domain={input.domain} adminUser={input.adminUser} {handoff} onRestart={restart} />
      {:else}
        <ErrorScreen
          step={failure?.step ?? ''}
          message={failure?.msg ?? 'Unknown error.'}
          output={failure?.output ?? ''}
          {logLines}
          {canResume}
          needsPassword={retryNeedsPassword}
          onRetry={(pw) => start(canResume, pw)}
          onBack={goBackToForm}
          onStartOver={isStaleStateFailure(failure) ? startOver : undefined}
        />
      {/if}
    </div>
  </main>
</div>
