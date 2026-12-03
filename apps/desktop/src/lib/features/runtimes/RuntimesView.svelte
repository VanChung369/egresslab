<script lang="ts">
  import Button from '$lib/components/buttons/Button.svelte';
  import Card from '$lib/components/data/Card.svelte';
  import Table from '$lib/components/data/Table.svelte';
  import EmptyState from '$lib/components/feedback/EmptyState.svelte';
  import ErrorBanner from '$lib/components/feedback/ErrorBanner.svelte';
  import Skeleton from '$lib/components/feedback/Skeleton.svelte';
  import Field from '$lib/components/inputs/Field.svelte';
  import Select from '$lib/components/inputs/Select.svelte';
  import TextInput from '$lib/components/inputs/TextInput.svelte';
  import Badge from '$lib/components/status/Badge.svelte';
  import Tag from '$lib/components/status/Tag.svelte';
  import { toApiError, type ApiError } from '$lib/api/errors';
  import PageHeader from '$lib/features/PageHeader.svelte';
  import { codeText, observedTone, shortId } from '$lib/features/presentation';
  import { formatDateTime, t } from '$lib/i18n/index.svelte';
  import { mutationsLocked, submit } from '$lib/state/operations.svelte';
  import { profileName, profilesState, refreshProfiles } from '$lib/state/profiles.svelte';
  import {
    observation,
    refreshRuntimes,
    runtimeLabel,
    runtimeState
  } from '$lib/state/runtime.svelte';
  import { trustableProviders } from '$lib/types/operations';

  const runtimes = runtimeState();
  const profiles = profilesState();

  let provider = $state<(typeof trustableProviders)[number]>('wsl');
  let target = $state('');
  let trustError = $state<ApiError | null>(null);

  const providerOptions = trustableProviders.map((value) => ({ value, label: value }));
  const canTrust = $derived(target.trim() !== '' && !mutationsLocked());

  async function trust(): Promise<void> {
    trustError = null;
    try {
      await submit({ kind: 'trust_runtime', provider, target: target.trim() });
      target = '';
    } catch (error) {
      trustError = toApiError(error);
    }
  }

  function refresh(): void {
    void refreshRuntimes();
    void refreshProfiles();
  }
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
    <div class="loading" role="status" aria-label={t('runtimes.loading')}>
      <Skeleton width="40%" />
      <Skeleton />
      <Skeleton width="70%" />
    </div>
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
                  {t(`runtimes.status.${seen?.status ?? 'unknown'}`)}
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
            </tr>
          {/each}
        </tbody>
      </Table>
    {/if}
  </Card>

  <Card title={t('runtimes.trust.title')}>
    <form
      class="trust"
      onsubmit={(event) => {
        event.preventDefault();
        if (canTrust) void trust();
      }}
    >
      <p class="text-secondary">{t('runtimes.trust.note')}</p>
      <div class="fields">
        <Field label={t('runtimes.trust.provider')} for="trust-provider">
          <Select id="trust-provider" bind:value={provider} options={providerOptions} />
        </Field>
        <Field
          label={t('runtimes.trust.target')}
          for="trust-target"
          hint={t('runtimes.trust.targetHint')}
        >
          <TextInput
            id="trust-target"
            bind:value={target}
            mono
            autocomplete="off"
            spellcheck={false}
          />
        </Field>
      </div>
      {#if trustError}
        <ErrorBanner error={trustError} title={t('runtimes.trust.failed')} />
      {/if}
      <div>
        <Button type="submit" variant="primary" icon="shield-check" disabled={!canTrust}>
          {t('runtimes.trust.submit')}
        </Button>
      </div>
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

<style>
  .loading {
    display: flex;
    flex-direction: column;
    gap: var(--space-md);
  }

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

  .fields {
    display: grid;
    grid-template-columns: minmax(140px, 200px) minmax(220px, 360px);
    gap: var(--space-md);
  }
</style>
