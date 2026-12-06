<script lang="ts">
  import Button from '$lib/components/buttons/Button.svelte';
  import Card from '$lib/components/data/Card.svelte';
  import Table from '$lib/components/data/Table.svelte';
  import Banner from '$lib/components/feedback/Banner.svelte';
  import EmptyState from '$lib/components/feedback/EmptyState.svelte';
  import ErrorBanner from '$lib/components/feedback/ErrorBanner.svelte';
  import Loading from '$lib/components/feedback/Loading.svelte';
  import Select from '$lib/components/inputs/Select.svelte';
  import TextInput from '$lib/components/inputs/TextInput.svelte';
  import Icon from '$lib/components/icons/Icon.svelte';
  import Modal from '$lib/components/overlays/Modal.svelte';
  import Badge from '$lib/components/status/Badge.svelte';
  import Tag from '$lib/components/status/Tag.svelte';
  import { toApiError, type ApiError } from '$lib/api/errors';
  import PageHeader from '$lib/features/PageHeader.svelte';
  import {
    codeText,
    observedTone,
    operationTone,
    shortId,
    stepText
  } from '$lib/features/presentation';
  import { formatDateTime, t } from '$lib/i18n/index.svelte';
  import { mutationsLocked, operationsState, submit } from '$lib/state/operations.svelte';
  import { profileName, profilesState, refreshProfiles } from '$lib/state/profiles.svelte';
  import {
    observation,
    refreshRuntimeTargets,
    refreshRuntimes,
    runtimeLabel,
    runtimeState
  } from '$lib/state/runtime.svelte';
  import {
    isTrustable,
    isUnfinished,
    operationKind,
    operationStatus,
    runtimeTargetPattern
  } from '$lib/types/operations';
  import { runtimeProvider } from '$lib/types/runtime';
  import { observedStatus } from '$lib/types/runtime-status';
  import type { TrustedRuntime } from '$lib/types/runtime-config';
  import type { RuntimeTarget } from '$lib/types/runtime-targets';

  const runtimes = runtimeState();
  const profiles = profilesState();

  let chosenTarget = $state('');
  let typedTarget = $state('');
  let trustError = $state<ApiError | null>(null);
  let untrusting = $state<TrustedRuntime | null>(null);
  let untrustError = $state<ApiError | null>(null);

  const discovered = $derived(runtimes.targets);
  const provider = $derived(isTrustable(discovered?.provider) ? discovered.provider : undefined);
  const listed = $derived(discovered !== null && discovered.error_code === undefined);
  // wsl.exe takes a name in any case, and macOS keeps Lima's instances on a case-insensitive disk.
  const sameTarget = (a: string | undefined, b: string) => a?.toLowerCase() === b.toLowerCase();
  const available = $derived(
    discovered?.items.filter(
      (item) =>
        !runtimes.config?.runtimes.some(
          (r) => r.provider === provider && sameTarget(r.target, item.name)
        )
    ) ?? []
  );

  const trustable = (item: RuntimeTarget) => item.running && item.helper;
  const picked = $derived(
    available.find((item) => item.name === chosenTarget) ??
      available.find(trustable) ??
      available.find((item) => item.running) ??
      available[0]
  );
  const targetOptions = $derived(
    available.map((item) => ({
      value: item.name,
      label: `${item.name} · ${t(
        !item.running
          ? 'runtimes.trust.stopped'
          : item.helper
            ? 'runtimes.trust.running'
            : 'runtimes.trust.noHelper'
      )}`,
      disabled: !trustable(item)
    }))
  );
  const target = $derived(listed ? (picked?.name ?? '') : typedTarget.trim());
  const typedInvalid = $derived(!listed && target !== '' && !runtimeTargetPattern.test(target));
  const unreachable = $derived(listed && picked !== undefined && !trustable(picked));
  const unreachableHint = $derived.by(() => {
    if (!unreachable || !picked) return undefined;
    if (picked.running) return t('runtimes.trust.helperMissing', { name: picked.name });
    return provider === runtimeProvider.lima
      ? t('runtimes.trust.startFirst', { name: picked.name })
      : t('runtimes.trust.stoppedWsl');
  });
  const canTrust = $derived(
    provider !== undefined &&
      runtimeTargetPattern.test(target) &&
      !unreachable &&
      !mutationsLocked()
  );
  const lastUntrust = $derived(
    operationsState().items.find((op) => op.kind === operationKind.untrustRuntime)
  );

  const boundCount = (runtimeId: string) =>
    runtimes.config?.bindings.filter((binding) => binding.runtime_id === runtimeId).length ?? 0;

  async function trust(): Promise<void> {
    if (!provider) return;
    trustError = null;
    try {
      await submit({ kind: operationKind.trustRuntime, provider, target });
      chosenTarget = '';
      typedTarget = '';
    } catch (error) {
      trustError = toApiError(error);
    }
  }

  async function confirmUntrust(): Promise<void> {
    const runtime = untrusting;
    untrusting = null;
    if (!runtime) return;
    untrustError = null;
    try {
      await submit({ kind: operationKind.untrustRuntime, runtime_id: runtime.id });
    } catch (error) {
      untrustError = toApiError(error);
    }
  }

  function refresh(): void {
    void refreshRuntimes();
    void refreshProfiles();
    void refreshRuntimeTargets();
  }

  // After the first reads, so that a slow list does not hold up the app's start.
  let targetsAsked = false;
  $effect(() => {
    if (runtimes.loaded && !targetsAsked) {
      targetsAsked = true;
      void refreshRuntimeTargets();
    }
  });
</script>

<PageHeader title={t('runtimes.title')} description={t('runtimes.description')}>
  {#snippet actions()}
    <Button icon="refresh" onclick={refresh}>{t('common.refresh')}</Button>
  {/snippet}
</PageHeader>

{#if runtimes.configError}
  <ErrorBanner error={runtimes.configError} title={t('runtimes.loadFailed')} />
{/if}

{#if !runtimes.loaded}
  <Card>
    <Loading label={t('runtimes.loading')} lines={3} />
  </Card>
{:else if runtimes.config}
  <Card title={t('runtimes.trusted.title')} count={runtimes.config.runtimes.length} flush>
    <div class="card-note">
      <p class="text-secondary">
        {#if runtimes.status?.observed_at}
          {t('runtimes.observedAt', { time: formatDateTime(runtimes.status.observed_at) })}
        {:else}
          {t('runtimes.notObserved')}
        {/if}
      </p>
      {#if runtimes.statusError}
        <ErrorBanner error={runtimes.statusError} title={t('runtimes.statusFailed')} />
      {:else if runtimes.status?.error_code}
        <p class="text-secondary">{codeText(runtimes.status.error_code)}</p>
      {/if}
      {#if untrustError}
        <ErrorBanner error={untrustError} title={t('runtimes.untrust.failed')} />
      {/if}
      {#if lastUntrust && isUnfinished(lastUntrust)}
        <Banner
          tone={operationTone(lastUntrust.status)}
          title={t(`operations.status.${lastUntrust.status}`)}
        >
          {t('runtimes.untrust.lastUnfinished', {
            runtime: runtimeLabel(lastUntrust.runtime_id),
            step: stepText(lastUntrust.step)
          })}
        </Banner>
      {:else if lastUntrust?.status === operationStatus.failed && lastUntrust.error_code}
        <Banner
          tone="critical"
          title={t('runtimes.untrust.lastFailed', {
            runtime: runtimeLabel(lastUntrust.runtime_id),
            step: stepText(lastUntrust.step)
          })}
        >
          {codeText(lastUntrust.error_code)}
        </Banner>
      {/if}
    </div>
    {#if runtimes.config.runtimes.length === 0}
      <EmptyState icon="server" title={t('runtimes.trusted.empty')} />
    {:else}
      <Table label={t('runtimes.trusted.title')}>
        <thead>
          <tr>
            <th>{t('runtimes.trusted.provider')}</th>
            <th>{t('runtimes.trusted.target')}</th>
            <th>{t('runtimes.trusted.connectivity')}</th>
            <th>{t('runtimes.trusted.helperEpoch')}</th>
            <th>{t('runtimes.trusted.id')}</th>
            <th>{t('runtimes.trusted.helperKey')}</th>
            <th>{t('runtimes.trusted.trustedAt')}</th>
            <th>{t('runtimes.trusted.actions')}</th>
          </tr>
        </thead>
        <tbody>
          {#each runtimes.config.runtimes as runtime (runtime.id)}
            {@const seen = observation(runtime.id)}
            <tr>
              <td><Tag>{runtime.provider}</Tag></td>
              <td class="text-code">{runtime.target ?? t('common.empty')}</td>
              <td>
                <Badge tone={seen ? observedTone[seen.status] : 'neutral'}>
                  {t(`runtimes.status.${seen?.status ?? observedStatus.unknown}`)}
                </Badge>
              </td>
              <td class="text-code" title={seen?.helper_epoch}
                >{seen?.helper_epoch ? shortId(seen.helper_epoch) : t('common.empty')}</td
              >
              <td class="text-code" title={runtime.id}>{shortId(runtime.id)}</td>
              <td class="text-code" title={runtime.public_key_sha256}
                >{shortId(runtime.public_key_sha256)}</td
              >
              <td
                ><time datetime={runtime.trusted_at}>{formatDateTime(runtime.trusted_at)}</time></td
              >
              <td>
                {#if boundCount(runtime.id) > 0}
                  <span class="text-secondary"
                    >{t('runtimes.untrust.inUse', { count: boundCount(runtime.id) })}</span
                  >
                {:else}
                  <Button
                    variant="ghost"
                    size="sm"
                    icon="shield-x"
                    disabled={mutationsLocked()}
                    onclick={() => (untrusting = runtime)}
                  >
                    {t('runtimes.untrust.submit')}
                  </Button>
                {/if}
              </td>
            </tr>
          {/each}
        </tbody>
      </Table>
    {/if}
  </Card>

  <Card title={t('runtimes.trust.title')}>
    {#snippet actions()}
      {#if provider}
        <span class="provider-meta">
          <Tag>{provider}</Tag>
          <span class="text-caption">{t('runtimes.trust.detected')}</span>
        </span>
      {/if}
    {/snippet}
    <form
      class="trust"
      onsubmit={(event) => {
        event.preventDefault();
        if (canTrust) void trust();
      }}
    >
      <p class="trust-note text-secondary">{t('runtimes.trust.note')}</p>
      {#if runtimes.targetsError}
        <ErrorBanner error={runtimes.targetsError} title={t('runtimes.trust.listFailed')} />
      {:else if !discovered}
        <div class="trust-state" role="status">
          <Icon name="loader" size={15} spin />
          <span>{t('runtimes.trust.reading')}</span>
        </div>
      {:else if !provider}
        <div class="trust-state">
          <Icon name="info" size={15} />
          <span>{t('runtimes.trust.unsupported')}</span>
        </div>
      {:else if discovered.error_code}
        <Banner tone="warning" title={t('runtimes.trust.listUnavailable', { provider })}>
          {codeText(discovered.error_code)}
        </Banner>
        <div class="trust-field">
          <label class="text-label" for="trust-target">{t('runtimes.trust.target')}</label>
          <div class="trust-controls">
            <div class="trust-input">
              <TextInput
                id="trust-target"
                bind:value={typedTarget}
                invalid={typedInvalid}
                mono
                autocomplete="off"
                spellcheck={false}
              />
            </div>
            <Button type="submit" variant="primary" icon="shield-check" disabled={!canTrust}>
              {t('runtimes.trust.submit')}
            </Button>
          </div>
          {#if typedInvalid}
            <p class="trust-error" role="alert">{t('runtimes.trust.targetInvalid')}</p>
          {:else}
            <p class="trust-hint text-caption">{t('runtimes.trust.targetHint')}</p>
          {/if}
        </div>
      {:else if discovered.items.length === 0}
        <div class="trust-state">
          <Icon name="server" size={15} />
          <span>{t(`runtimes.trust.noneFound.${provider}`)}</span>
        </div>
      {:else if available.length === 0}
        <div class="trust-state ok">
          <Icon name="check-circle" size={15} />
          <span>{t('runtimes.trust.allTrusted', { provider })}</span>
        </div>
      {:else}
        <div class="trust-field">
          <label class="text-label" for="trust-target">{t('runtimes.trust.target')}</label>
          <div class="trust-controls">
            <div class="trust-input">
              <Select
                id="trust-target"
                value={picked?.name}
                options={targetOptions}
                onchange={(target) => (chosenTarget = target)}
              />
            </div>
            <Button type="submit" variant="primary" icon="shield-check" disabled={!canTrust}>
              {t('runtimes.trust.submit')}
            </Button>
          </div>
          {#if unreachableHint}
            <div class="trust-callout" role="status">
              <span class="trust-callout-icon"><Icon name="alert-triangle" size={15} /></span>
              <span>{unreachableHint}</span>
            </div>
          {/if}
        </div>
      {/if}
      {#if trustError}
        <ErrorBanner error={trustError} title={t('runtimes.trust.failed')} />
      {/if}
    </form>
  </Card>

  <Card title={t('runtimes.bindings.title')} count={runtimes.config.bindings.length} flush>
    <div class="card-note">
      <p class="text-secondary">{t('runtimes.bindings.note')}</p>
      {#if profiles.profilesError}
        <ErrorBanner
          error={profiles.profilesError}
          title={t('runtimes.bindings.namesUnavailable')}
        />
      {/if}
    </div>
    {#if runtimes.config.bindings.length === 0}
      <EmptyState icon="link" title={t('runtimes.bindings.empty')} />
    {:else}
      <Table label={t('runtimes.bindings.title')}>
        <thead>
          <tr>
            <th>{t('runtimes.bindings.profile')}</th>
            <th>{t('runtimes.bindings.runtime')}</th>
            <th>{t('runtimes.bindings.namespace')}</th>
            <th>{t('runtimes.bindings.helperEpoch')}</th>
            <th>{t('runtimes.bindings.updatedAt')}</th>
          </tr>
        </thead>
        <tbody>
          {#each runtimes.config.bindings as binding (binding.profile_id)}
            <tr>
              <td title={binding.profile_id}>{profileName(binding.profile_id)}</td>
              <td title={binding.runtime_id}>{runtimeLabel(binding.runtime_id)}</td>
              <td class="text-code">{binding.namespace ?? t('common.empty')}</td>
              <td class="text-code" title={binding.helper_epoch}
                >{binding.helper_epoch ? shortId(binding.helper_epoch) : t('common.empty')}</td
              >
              <td
                ><time datetime={binding.updated_at}>{formatDateTime(binding.updated_at)}</time></td
              >
            </tr>
          {/each}
        </tbody>
      </Table>
    {/if}
  </Card>
{/if}

<Modal
  open={untrusting !== null}
  tone="warning"
  icon="shield-x"
  title={t('runtimes.untrust.title', { runtime: untrusting ? runtimeLabel(untrusting.id) : '' })}
  description={t('runtimes.untrust.body')}
  onclose={() => (untrusting = null)}
>
  {#snippet footer()}
    <Button onclick={() => (untrusting = null)}>{t('common.cancel')}</Button>
    <Button variant="danger" disabled={mutationsLocked()} onclick={confirmUntrust}
      >{t('runtimes.untrust.submit')}</Button
    >
  {/snippet}
</Modal>

<style>
  .card-note {
    display: flex;
    flex-direction: column;
    gap: var(--space-md);
    padding: var(--space-md) var(--space-lg);
    border-bottom: 1px solid var(--color-border);
  }

  .trust {
    display: flex;
    flex-direction: column;
    gap: var(--space-md);
  }

  .provider-meta {
    display: inline-flex;
    align-items: center;
    gap: 8px;
  }

  .trust-note {
    max-width: 62ch;
    margin: 0;
  }

  .trust-field {
    display: flex;
    flex-direction: column;
    gap: 8px;
  }

  .trust-controls {
    display: flex;
    align-items: center;
    gap: 10px;
    flex-wrap: wrap;
  }

  .trust-input {
    flex: 1 1 280px;
    max-width: 380px;
  }

  .trust-input :global(button.select),
  .trust-input :global(input) {
    width: 100%;
  }

  .trust-callout {
    display: inline-flex;
    align-items: flex-start;
    gap: 8px;
    max-width: 560px;
    padding: 8px 12px;
    border-radius: var(--radius-control);
    border: 1px solid var(--color-warning-border);
    background: var(--color-warning-background);
    color: var(--color-text-secondary);
    font-size: 12.5px;
    line-height: 1.45;
  }

  .trust-callout-icon {
    display: inline-flex;
    flex: none;
    margin-top: 2px;
    color: var(--color-warning);
  }

  .trust-state {
    display: inline-flex;
    align-items: center;
    gap: 8px;
    align-self: flex-start;
    padding: 8px 12px;
    border-radius: var(--radius-control);
    border: 1px solid var(--color-border);
    background: var(--color-surface-sunken);
    color: var(--color-text-secondary);
    font-size: 13px;
  }

  .trust-state.ok {
    border-color: var(--color-success-border);
    background: var(--color-success-background);
    color: var(--color-success);
  }

  .trust-hint {
    margin: 0;
  }

  .trust-error {
    margin: 0;
    font-size: 12.5px;
    color: var(--color-critical);
  }
</style>
