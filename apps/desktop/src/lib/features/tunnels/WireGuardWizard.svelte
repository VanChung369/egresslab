<script lang="ts">
  import { onDestroy } from 'svelte';
  import Button from '$lib/components/buttons/Button.svelte';
  import CodeBlock from '$lib/components/data/CodeBlock.svelte';
  import KeyValueList from '$lib/components/data/KeyValueList.svelte';
  import Banner from '$lib/components/feedback/Banner.svelte';
  import ErrorBanner from '$lib/components/feedback/ErrorBanner.svelte';
  import ProgressBar from '$lib/components/feedback/ProgressBar.svelte';
  import Icon from '$lib/components/icons/Icon.svelte';
  import Field from '$lib/components/inputs/Field.svelte';
  import Select from '$lib/components/inputs/Select.svelte';
  import Switch from '$lib/components/inputs/Switch.svelte';
  import TextInput from '$lib/components/inputs/TextInput.svelte';
  import Modal from '$lib/components/overlays/Modal.svelte';
  import CheckRow, { type CheckRowStatus } from '$lib/components/patterns/CheckRow.svelte';
  import HorizontalSteps from '$lib/components/patterns/HorizontalSteps.svelte';
  import Lifecycle from '$lib/components/patterns/Lifecycle.svelte';
  import SettingRow from '$lib/components/patterns/SettingRow.svelte';
  import { lifecycleState } from '$lib/components/patterns/lifecycle';
  import { controllerErrorCodes, toApiError, type ApiError } from '$lib/api/errors';
  import {
    discardWireGuardConfig,
    prepareWireGuardConfig,
    type ConfigSource,
    type WireGuardPreview
  } from '$lib/api/transport/native';
  import { codeText, operationTone, stepText } from '$lib/features/presentation';
  import { t } from '$lib/i18n/index.svelte';
  import { openCreateProxy } from '$lib/state/modals.svelte';
  import {
    mutationsLocked,
    operationsState,
    stagePreparedConfig,
    submit,
    waitForOperation
  } from '$lib/state/operations.svelte';
  import {
    addProfile,
    profileRoute,
    profilesState,
    routeStateOf
  } from '$lib/state/profiles.svelte';
  import { observation, runtimeLabel, runtimeState } from '$lib/state/runtime.svelte';
  import { isActive, operationKind, operationStatus } from '$lib/types/operations';
  import { nameFits, nameLengthRange, nameTooLong, trimName } from '$lib/types/profile';
  import { observedStatus } from '$lib/types/runtime-status';
  import { routeState } from '$lib/types/routes';

  let {
    onclose,
    ondetails
  }: {
    onclose: () => void;
    ondetails: (profileId: string) => void;
  } = $props();

  type Phase = 'paste' | 'validate' | 'connect';
  let phase = $state<Phase>('paste');
  let name = $state('');
  let chosenRuntime = $state<string>();
  let summary = $state<WireGuardPreview | null>(null);
  let source = $state<ConfigSource>();
  let profileId = $state<string>();
  let importId = $state<string>();
  let stagedId = $state<string>();
  let connectId = $state<string>();
  let busy = $state(false);
  let error = $state<ApiError | null>(null);
  let pollAbort: AbortController | null = null;
  let pendingConfig = $state(false);

  const profiles = profilesState();
  const runtimes = runtimeState();
  const operations = operationsState();
  const runtimeOptions = $derived(
    (runtimes.config?.runtimes ?? []).map((runtime) => ({
      value: runtime.id,
      label: runtimeLabel(runtime.id)
    }))
  );
  const runtimeId = $derived(chosenRuntime ?? runtimeOptions[0]?.value);
  const runtime = $derived(runtimeId ? observation(runtimeId) : undefined);
  const importOp = $derived(operations.items.find((operation) => operation.id === importId));
  const connectOp = $derived(operations.items.find((operation) => operation.id === connectId));
  const connectFailure = $derived(
    connectOp && !isActive(connectOp) && connectOp.status !== operationStatus.succeeded
      ? connectOp
      : undefined
  );
  const stageUnavailable = $derived(
    connectFailure?.error_code === controllerErrorCodes.stageNotFound
  );
  const staged = $derived(Boolean(stagedId) || importOp?.status === operationStatus.succeeded);
  const connected = $derived(profileId ? routeStateOf(profileId) === routeState.ready : false);
  const route = $derived(profileId ? profileRoute(profileId) : undefined);
  const nameTaken = $derived(
    profiles.profiles.some(
      (profile) =>
        profile.id !== profileId && profile.name.toLowerCase() === trimName(name).toLowerCase()
    )
  );
  const nameValid = $derived(nameFits(name));
  const phases: Phase[] = ['paste', 'validate', 'connect'];
  const hsteps = $derived(
    phases.map((item) => ({
      label: t(`tunnels.import.step.${item}`),
      state: (item === phase
        ? 'current'
        : phases.indexOf(item) < phases.indexOf(phase)
          ? 'done'
          : 'pending') as 'done' | 'current' | 'pending'
    }))
  );

  const sanitizedConf = $derived(
    summary
      ? [
          '[Interface]',
          `PrivateKey = <${t('tunnels.import.privateKeyHidden')}>`,
          `Address = ${summary.address ?? t('common.empty')}`,
          '',
          '[Peer]',
          `PublicKey = ${summary.peer_public_key ?? t('common.empty')}`,
          `Endpoint = ${summary.endpoint ?? t('common.empty')}`,
          `AllowedIPs = ${summary.allowed_ips ?? t('common.empty')}`,
          `PersistentKeepalive = ${summary.keepalive ?? t('common.empty')}`
        ].join('\n')
      : ''
  );

  const previewItems = $derived(
    summary
      ? [
          {
            label: t('tunnels.import.endpoint'),
            value: summary.endpoint ?? t('common.empty'),
            mono: true
          },
          {
            label: t('tunnels.import.address'),
            value: summary.address ?? t('common.empty'),
            mono: true
          },
          {
            label: t('tunnels.import.publicKey'),
            value: summary.peer_public_key ?? t('common.empty'),
            mono: true
          },
          { label: 'AllowedIPs', value: summary.allowed_ips ?? t('common.empty'), mono: true },
          {
            label: t('tunnels.import.keepalive'),
            value: summary.keepalive ? `${summary.keepalive} s` : t('common.empty')
          }
        ]
      : []
  );

  const runtimeReady = $derived(
    runtime?.status === observedStatus.online && runtime?.config_import === true
  );

  const validationChecks = $derived.by(() => {
    if (!summary) return [];
    const list: { status: CheckRowStatus; title: string; desc: string; label?: string }[] = [
      {
        status: summary.private_key_format_valid ? 'pass' : 'fail',
        title: 'PrivateKey',
        desc: t(
          summary.private_key_format_valid
            ? 'tunnels.import.check.privateKey'
            : 'tunnels.import.check.privateKeyInvalid'
        )
      },
      summary.address
        ? { status: 'pass', title: '[Interface] Address', desc: summary.address }
        : { status: 'fail', title: '[Interface] Address', desc: t('tunnels.import.check.missing') },
      summary.peer_public_key
        ? { status: 'pass', title: '[Peer] PublicKey', desc: summary.peer_public_key }
        : { status: 'fail', title: '[Peer] PublicKey', desc: t('tunnels.import.check.missing') },
      summary.endpoint
        ? { status: 'pass', title: '[Peer] Endpoint', desc: summary.endpoint }
        : { status: 'fail', title: '[Peer] Endpoint', desc: t('tunnels.import.check.missing') },
      summary.allowed_ips
        ? { status: 'pass', title: 'AllowedIPs', desc: summary.allowed_ips }
        : { status: 'warn', title: 'AllowedIPs', desc: t('tunnels.import.check.allowedIpsWarn') },
      runtimeReady
        ? {
            status: 'pass',
            title: t('tunnels.runtime'),
            desc: runtimeId ? runtimeLabel(runtimeId) : t('common.empty')
          }
        : {
            status: 'fail',
            title: t('tunnels.runtime'),
            desc:
              runtime?.status === observedStatus.online
                ? t('profiles.importNeedsUpdate')
                : t('profiles.editImportOffline')
          }
    ];
    return list;
  });

  const validationErrors = $derived(
    validationChecks.filter((item) => item.status === 'fail').length
  );

  const connectLifecycle = $derived.by(() => {
    const active = connectOp ? isActive(connectOp) : false;
    const labels = [
      t('tunnels.imported'),
      t('tunnels.step.lab'),
      t('tunnels.step.tunnel'),
      t('tunnels.step.reserved'),
      t('tunnels.step.monitor')
    ];
    const doneCount = connected
      ? 5
      : route?.reservation
        ? 4
        : route?.tunnel?.lab_state
          ? 3
          : staged
            ? 1
            : 0;
    return labels.map((label, index) => ({
      label,
      state:
        index < doneCount
          ? lifecycleState.done
          : index === doneCount
            ? connectFailure
              ? lifecycleState.failed
              : active || !connected
                ? lifecycleState.current
                : lifecycleState.pending
            : lifecycleState.pending
    }));
  });

  onDestroy(() => {
    pollAbort?.abort();
    if (pendingConfig) void discardWireGuardConfig().catch(() => undefined);
  });

  async function discardPendingConfig(): Promise<void> {
    if (!pendingConfig) return;
    try {
      await discardWireGuardConfig();
      pendingConfig = false;
    } catch (cause) {
      error = toApiError(cause);
    }
  }

  async function retryDiscardPendingConfig(): Promise<void> {
    if (busy) return;
    busy = true;
    error = null;
    await discardPendingConfig();
    busy = false;
  }

  async function load(next: ConfigSource): Promise<void> {
    busy = true;
    error = null;
    try {
      const loaded = await prepareWireGuardConfig(next);
      if (loaded) {
        pendingConfig = true;
        summary = loaded;
        source = next;
        importId = undefined;
        stagedId = undefined;
        connectId = undefined;
      }
    } catch (cause) {
      error = toApiError(cause);
    } finally {
      busy = false;
    }
  }

  async function ensureStaged(): Promise<boolean> {
    if (stagedId) {
      await discardPendingConfig();
      return true;
    }
    if (!summary || !runtimeId || !runtimeReady || mutationsLocked()) return false;
    const id = runtimeId;
    chosenRuntime = id;
    if (!profileId) {
      const profile = await addProfile(trimName(name), undefined, id);
      profileId = profile?.id ?? profiles.profiles.find((item) => item.name === trimName(name))?.id;
    }
    if (!profileId) return false;
    const operation = await stagePreparedConfig(profileId, id);
    importId = operation?.id;
    if (!operation) return false;
    pollAbort?.abort();
    const controller = new AbortController();
    pollAbort = controller;
    const finished = await waitForOperation(operation, controller.signal);
    stagedId = finished.status === operationStatus.succeeded ? finished.stage_id : undefined;
    if (stagedId) await discardPendingConfig();
    return Boolean(stagedId);
  }

  async function saveStopped(): Promise<void> {
    if (busy || mutationsLocked()) return;
    busy = true;
    error = null;
    try {
      const ok = await ensureStaged();
      if (ok && !pendingConfig) onclose();
    } catch (cause) {
      if (!pollAbort?.signal.aborted) error = toApiError(cause);
    } finally {
      busy = false;
    }
  }

  async function connect(): Promise<void> {
    if (busy || mutationsLocked() || stageUnavailable) return;
    busy = true;
    error = null;
    try {
      if (phase === 'validate' && !(await ensureStaged())) return;
      if (!profileId || !runtimeId || !stagedId) return;
      connectId = (
        await submit({
          kind: operationKind.connectProfile,
          profile_id: profileId,
          runtime_id: runtimeId,
          stage_id: stagedId
        })
      ).id;
      phase = 'connect';
    } catch (cause) {
      if (!pollAbort?.signal.aborted) error = toApiError(cause);
    } finally {
      busy = false;
    }
  }

  async function reviewConfig(): Promise<void> {
    if (busy) return;
    pollAbort?.abort();
    pollAbort = null;
    summary = null;
    source = undefined;
    importId = undefined;
    stagedId = undefined;
    connectId = undefined;
    phase = 'paste';
    await retryDiscardPendingConfig();
  }
</script>

<Modal open width="md" title={t('tunnels.addWireGuard')} dismissible={!busy} {onclose}>
  {#snippet headerExtra()}
    <HorizontalSteps steps={hsteps} label={t('tunnels.addWireGuard')} />
  {/snippet}

  {#if phase === 'paste'}
    <div class="meta-row">
      <div class="meta-name">
        <Field
          label={t('tunnels.import.name')}
          for="tunnel-name"
          error={nameTaken
            ? t('profiles.nameTaken')
            : nameTooLong(name)
              ? t('profiles.nameTooLong', { max: nameLengthRange.max })
              : undefined}
        >
          <TextInput
            id="tunnel-name"
            bind:value={name}
            invalid={nameTaken || nameTooLong(name)}
            disabled={busy || Boolean(profileId)}
            placeholder={t('tunnels.import.namePlaceholder')}
            autocomplete="off"
          />
        </Field>
      </div>
      <div class="meta-runtime">
        <Field
          label={t('tunnels.runtime')}
          for="tunnel-runtime"
          hint={runtimeOptions.length ? undefined : t('profiles.editImportNoRuntime')}
        >
          <Select
            id="tunnel-runtime"
            options={runtimeOptions}
            value={runtimeId}
            disabled={busy || Boolean(profileId)}
            onchange={(value) => (chosenRuntime = value)}
          />
        </Field>
      </div>
    </div>

    {#if !summary}
      <div class="drop-box">
        <span class="drop-icon"><Icon name="file" size={20} /></span>
        <strong>{t('tunnels.import.config')}</strong>
        <p class="text-caption">{t('tunnels.import.configHint')}</p>
        <div class="actions">
          <Button icon="copy" disabled={busy} onclick={() => void load('clipboard')}>
            {t('tunnels.import.paste')}
          </Button>
          <Button icon="upload" disabled={busy} onclick={() => void load('file')}>
            {t('tunnels.import.chooseFile')}
          </Button>
        </div>
      </div>
    {:else}
      <div class="conf-preview">
        <div class="conf-head">
          <span class="text-label">
            {t('tunnels.import.loaded')}
            {#if source}
              · {t(`tunnels.import.source.${source}`)}
            {/if}
          </span>
          <div class="actions">
            <Button
              size="xs"
              variant="ghost"
              icon="copy"
              disabled={busy}
              onclick={() => void load('clipboard')}
            >
              {t('tunnels.import.paste')}
            </Button>
            <Button
              size="xs"
              variant="ghost"
              icon="upload"
              disabled={busy}
              onclick={() => void load('file')}
            >
              {t('tunnels.import.chooseFile')}
            </Button>
          </div>
        </div>
        <CodeBlock>{sanitizedConf}</CodeBlock>
      </div>
    {/if}

    <SettingRow
      boxed
      title={t('tunnels.import.makeProfile')}
      description={t('tunnels.import.isolatedProfile')}
      lockLabel={t('profiles.required')}
    >
      {#snippet control()}
        <Switch checked locked label={t('tunnels.import.makeProfile')} />
      {/snippet}
    </SettingRow>
  {:else if phase === 'validate'}
    {#if validationErrors > 0}
      <Banner
        tone="critical"
        title={t('tunnels.import.validationErrors', { count: validationErrors })}
      >
        {t('tunnels.import.validationErrorsHint')}
      </Banner>
    {:else}
      <Banner tone="info" title={t('tunnels.import.validationValid')}>
        {t('tunnels.import.validationValidHint')}
      </Banner>
    {/if}

    <KeyValueList items={previewItems} />

    <div class="checks-scroll">
      {#each validationChecks as check (check.title)}
        <CheckRow
          status={check.status}
          title={check.title}
          description={check.desc}
          label={check.label}
        />
      {/each}
    </div>

    {#if importOp}
      <Banner
        tone={operationTone(importOp.status)}
        title={t(`operations.status.${importOp.status}`)}
      >
        {importOp.error_code ? codeText(importOp.error_code) : stepText(importOp.step)}
      </Banner>
    {/if}
  {:else}
    <div class="connect-head">
      <strong>{trimName(name)}</strong>
      <span class="text-caption">
        {connectOp
          ? `${t(`operations.status.${connectOp.status}`)} · ${stepText(connectOp.step)}`
          : t('tunnels.import.step.connect')}
      </span>
    </div>

    <Lifecycle label={t('tunnels.addWireGuard')} steps={connectLifecycle} />

    {#if !connected && (!connectOp || isActive(connectOp))}
      <ProgressBar label={t('tunnels.import.step.connect')} />
      <p class="text-caption">{t('tunnels.import.connectHint')}</p>
    {/if}

    {#if connectFailure}
      <Banner
        tone={operationTone(connectFailure.status)}
        title={t(`operations.status.${connectFailure.status}`)}
      >
        {stageUnavailable
          ? t('tunnels.import.stageUnavailable')
          : connectFailure.error_code
            ? codeText(connectFailure.error_code)
            : stepText(connectFailure.step)}
      </Banner>
    {/if}

    {#if connected}
      <Banner
        tone="success"
        icon="shield-check"
        title={route?.reservation?.egress_ipv4 ?? t('routes.state.ready')}
      >
        {t('tunnels.import.readyBody')}
      </Banner>
    {/if}
  {/if}

  {#if error}<ErrorBanner {error} />{/if}

  {#snippet footerStart()}
    {#if phase === 'validate'}
      <Button
        variant="ghost"
        disabled={busy || Boolean(importOp && isActive(importOp))}
        onclick={() => (phase = 'paste')}
      >
        {t('tunnels.import.backToEdit')}
      </Button>
    {/if}
    {#if pendingConfig && (stagedId || !summary)}
      <Button variant="ghost" disabled={busy} onclick={() => void retryDiscardPendingConfig()}>
        {t('tunnels.import.discardPending')}
      </Button>
    {/if}
  {/snippet}

  {#snippet footer()}
    {#if phase === 'paste'}
      <Button disabled={busy} onclick={onclose}>{t('common.cancel')}</Button>
      <Button
        variant="primary"
        disabled={busy || !summary || !runtimeId || !nameValid || nameTaken}
        onclick={() => (phase = 'validate')}
      >
        {t('tunnels.import.validate')}
      </Button>
    {:else if phase === 'validate'}
      <Button
        disabled={busy || mutationsLocked() || validationErrors > 0}
        onclick={() => void saveStopped()}
      >
        {t('tunnels.import.saveStopped')}
      </Button>
      <Button
        icon="plug"
        variant="primary"
        {busy}
        disabled={mutationsLocked() || validationErrors > 0}
        onclick={() => void connect()}
      >
        {t('tunnels.import.importAndConnect')}
      </Button>
    {:else}
      <Button disabled={busy} onclick={onclose}>{t('common.close')}</Button>
      {#if profileId && connected}
        {@const id = profileId}
        <Button icon="lock" onclick={() => ondetails(id)}>
          {t('tunnels.import.openTunnel')}
        </Button>
        <Button variant="primary" icon="plus" onclick={() => openCreateProxy(id)}>
          {t('tunnels.import.createProxyOnTunnel')}
        </Button>
      {:else if stageUnavailable}
        <Button variant="primary" {busy} onclick={() => void reviewConfig()}>
          {t('tunnels.import.reviewConfig')}
        </Button>
      {:else if !connectOp || !isActive(connectOp)}
        <Button
          variant="primary"
          icon="refresh"
          {busy}
          disabled={mutationsLocked()}
          onclick={() => void connect()}
        >
          {t('tunnels.import.retry')}
        </Button>
      {/if}
    {/if}
  {/snippet}
</Modal>

<style>
  .meta-row {
    display: flex;
    gap: 12px;
    align-items: flex-start;
    flex-wrap: wrap;
  }

  .meta-name {
    flex: 1 1 240px;
  }

  .meta-runtime {
    width: 210px;
    flex: 0 1 210px;
  }

  .meta-runtime :global(button.select) {
    width: 100%;
  }

  .drop-box {
    display: flex;
    flex-direction: column;
    align-items: center;
    text-align: center;
    gap: 8px;
    padding: 24px;
    border: 1.5px dashed var(--color-border-strong);
    border-radius: var(--radius-card);
    background: var(--color-surface-sunken);
  }

  .drop-icon {
    display: grid;
    place-items: center;
    width: 44px;
    height: 44px;
    border-radius: 12px;
    border: 1px dashed var(--color-border-strong);
    background: var(--color-surface-raised);
    color: var(--color-accent);
  }

  .conf-preview {
    display: flex;
    flex-direction: column;
    gap: 6px;
  }

  .conf-head {
    display: flex;
    align-items: center;
    justify-content: space-between;
    gap: 8px;
  }

  .actions {
    display: flex;
    gap: 8px;
    flex-wrap: wrap;
    margin-top: 4px;
  }

  .checks-scroll {
    max-height: 240px;
    overflow: auto;
  }

  .connect-head {
    display: flex;
    flex-direction: column;
    gap: 4px;
  }
</style>
