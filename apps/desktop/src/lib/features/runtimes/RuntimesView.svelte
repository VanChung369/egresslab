<script lang="ts">
  import { onMount } from 'svelte';
  import Button from '$lib/components/buttons/Button.svelte';
  import Card from '$lib/components/data/Card.svelte';
  import Table from '$lib/components/data/Table.svelte';
  import EmptyState from '$lib/components/feedback/EmptyState.svelte';
  import ErrorBanner from '$lib/components/feedback/ErrorBanner.svelte';
  import Skeleton from '$lib/components/feedback/Skeleton.svelte';
  import Tag from '$lib/components/status/Tag.svelte';
  import { toApiError, type ApiError } from '$lib/api/errors';
  import { getProfiles } from '$lib/api/services/profiles';
  import { apiConfig } from '$lib/api/config';
  import { getRuntimeConfig } from '$lib/api/services/runtime-config';
  import { createRefreshGate } from '$lib/refresh';
  import { formatDateTime, t } from '$lib/i18n/index.svelte';
  import type { RoutingProfile } from '$lib/types/profile';
  import type { RuntimeConfig } from '$lib/types/runtime-config';

  let config = $state<RuntimeConfig | null>(null);
  let profiles = $state<RoutingProfile[]>([]);
  let error = $state<ApiError | null>(null);
  let profileError = $state<ApiError | null>(null);
  let loading = $state(true);

  const refreshes = createRefreshGate();

  async function refresh(quiet = false): Promise<void> {
    const ticket = refreshes.start(quiet);
    if (ticket === undefined) return;

    try {
      const [saved, named] = await Promise.allSettled([getRuntimeConfig(), getProfiles()]);
      if (!refreshes.isLatest(ticket)) return;

      if (saved.status === 'fulfilled') {
        config = saved.value;
        error = null;
      } else {
        config = null;
        error = toApiError(saved.reason);
      }

      if (named.status === 'fulfilled') {
        profiles = named.value;
        profileError = null;
      } else {
        profileError = toApiError(named.reason);
      }
    } finally {
      if (refreshes.isLatest(ticket)) loading = false;
      refreshes.finish();
    }
  }

  onMount(() => {
    void refresh();
    const timer = window.setInterval(() => void refresh(true), apiConfig.refreshIntervalMs);
    return () => window.clearInterval(timer);
  });

  function profileName(id: string): string {
    return profiles.find((p) => p.id === id)?.name ?? id;
  }

  function runtimeName(id: string): string {
    const runtime = config?.runtimes.find((r) => r.id === id);
    if (!runtime) return id;
    return runtime.target ? `${runtime.provider} · ${runtime.target}` : runtime.provider;
  }

  function short(value: string): string {
    return value.length > 16 ? `${value.slice(0, 16)}…` : value;
  }
</script>

<header class="page-header">
  <div class="heading">
    <h1>{t('runtimes.title')}</h1>
    <p class="text-secondary">{t('runtimes.description')}</p>
  </div>
  <Button icon="refresh" onclick={() => void refresh()}>{t('common.refresh')}</Button>
</header>

{#if error}
  <ErrorBanner {error} title={t('runtimes.loadFailed')} />
{/if}

{#if loading}
  <Card>
    <div class="loading" role="status" aria-label={t('runtimes.loading')}>
      <Skeleton width="40%" />
      <Skeleton />
      <Skeleton width="70%" />
    </div>
  </Card>
{:else if config}
  <Card title={t('runtimes.trusted.title')} count={config.runtimes.length} flush>
    {#if config.runtimes.length === 0}
      <EmptyState icon="server" title={t('runtimes.trusted.empty')} />
    {:else}
      <Table label={t('runtimes.trusted.title')}>
        <thead>
          <tr>
            <th>{t('runtimes.trusted.provider')}</th>
            <th>{t('runtimes.trusted.target')}</th>
            <th>{t('runtimes.trusted.id')}</th>
            <th>{t('runtimes.trusted.helperKey')}</th>
            <th>{t('runtimes.trusted.trustedAt')}</th>
          </tr>
        </thead>
        <tbody>
          {#each config.runtimes as runtime (runtime.id)}
            <tr>
              <td><Tag>{runtime.provider}</Tag></td>
              <td class="text-code">{runtime.target ?? t('common.empty')}</td>
              <td class="text-code" title={runtime.id}>{short(runtime.id)}</td>
              <td class="text-code" title={runtime.public_key_sha256}
                >{short(runtime.public_key_sha256)}</td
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

  <Card title={t('runtimes.bindings.title')} count={config.bindings.length} flush>
    <div class="card-note">
      <p class="text-secondary">{t('runtimes.bindings.note')}</p>
      {#if profileError}
        <ErrorBanner error={profileError} title={t('runtimes.bindings.namesUnavailable')} />
      {/if}
    </div>
    {#if config.bindings.length === 0}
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
          {#each config.bindings as binding (binding.profile_id)}
            <tr>
              <td title={binding.profile_id}>{profileName(binding.profile_id)}</td>
              <td title={binding.runtime_id}>{runtimeName(binding.runtime_id)}</td>
              <td class="text-code">{binding.namespace ?? t('common.empty')}</td>
              <td class="text-code" title={binding.helper_epoch}
                >{binding.helper_epoch ? short(binding.helper_epoch) : t('common.empty')}</td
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
  .page-header {
    display: flex;
    flex-wrap: wrap;
    align-items: flex-end;
    justify-content: space-between;
    gap: var(--space-lg);
  }

  .heading {
    display: flex;
    flex-direction: column;
    gap: var(--space-xs);
    max-width: 720px;
  }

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
</style>
