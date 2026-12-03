<script lang="ts">
  import { onMount } from 'svelte';
  import ErrorBanner from '$lib/components/ErrorBanner.svelte';
  import { toApiError, type ApiError } from '$lib/api/errors';
  import { getProfiles, type RoutingProfile } from '$lib/api/profiles';
  import { getRuntimeConfig, type RuntimeConfig } from '$lib/api/runtime';
  import { createRefreshGate } from '$lib/refresh';
  import { formatDateTime, t } from '$lib/i18n/index.svelte';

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
    const timer = window.setInterval(() => void refresh(true), 15_000);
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

<div class="page-header">
  <div>
    <h1>{t('runtimes.title')}</h1>
    <p>{t('runtimes.description')}</p>
  </div>
  <button type="button" onclick={() => void refresh()}>{t('common.refresh')}</button>
</div>

{#if error}
  <ErrorBanner {error} title={t('runtimes.loadFailed')} />
{/if}

{#if loading}
  <p class="text-muted">{t('runtimes.loading')}</p>
{:else if config}
  <section>
    <h2>
      {t('runtimes.trusted.title')} <span class="text-muted">({config.runtimes.length})</span>
    </h2>
    {#if config.runtimes.length === 0}
      <p class="text-muted">{t('runtimes.trusted.empty')}</p>
    {:else}
      <table>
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
              <td>{runtime.provider}</td>
              <td class="text-code">{runtime.target ?? t('common.empty')}</td>
              <td class="text-code" title={runtime.id}>{short(runtime.id)}</td>
              <td class="text-code" title={runtime.public_key_sha256}
                >{short(runtime.public_key_sha256)}</td
              >
              <td>{formatDateTime(runtime.trusted_at)}</td>
            </tr>
          {/each}
        </tbody>
      </table>
    {/if}
  </section>

  <section>
    <h2>
      {t('runtimes.bindings.title')} <span class="text-muted">({config.bindings.length})</span>
    </h2>
    <p class="text-muted">{t('runtimes.bindings.note')}</p>
    {#if profileError}
      <ErrorBanner error={profileError} title={t('runtimes.bindings.namesUnavailable')} />
    {/if}
    {#if config.bindings.length === 0}
      <p class="text-muted">{t('runtimes.bindings.empty')}</p>
    {:else}
      <table>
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
              <td>{formatDateTime(binding.updated_at)}</td>
            </tr>
          {/each}
        </tbody>
      </table>
    {/if}
  </section>
{/if}

<style>
  .page-header {
    display: flex;
    justify-content: space-between;
    align-items: flex-start;
    gap: 16px;
    margin-bottom: 20px;
  }

  .page-header p {
    max-width: 640px;
  }

  section {
    margin-bottom: 28px;
  }
</style>
