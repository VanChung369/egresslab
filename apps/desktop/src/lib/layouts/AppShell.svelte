<script lang="ts">
  import { onMount, type Snippet } from 'svelte';
  import { toApiError, type ApiError } from '$lib/api/errors';
  import { getHealth, type Health } from '$lib/api/runtime';
  import { locale, locales, setLocale, t, type Locale } from '$lib/i18n/index.svelte';

  let { children }: { children: Snippet } = $props();

  let health = $state<Health | null>(null);
  let error = $state<ApiError | null>(null);

  onMount(() => {
    getHealth().then(
      (value) => (health = value),
      (reason) => (error = toApiError(reason))
    );
  });
</script>

<div class="shell">
  <header class="topbar">
    <strong>EgressLab</strong>
    <div class="status">
      <span class="controller">
        {#if health}
          {t('app.controller', {
            version: health.version,
            platform: health.platform,
            mode: health.mode
          })}
        {:else if error}
          <span class="bad">{t('app.controllerUnavailable')} · {error.code}</span>
        {:else}
          {t('app.connecting')}
        {/if}
      </span>
      <select
        aria-label={t('app.language')}
        value={locale()}
        onchange={(event) => setLocale(event.currentTarget.value as Locale)}
      >
        {#each locales as option (option.code)}
          <option value={option.code}>{option.name}</option>
        {/each}
      </select>
    </div>
  </header>

  <main>
    {@render children()}
  </main>
</div>

<style>
  .shell {
    min-height: 100vh;
    display: flex;
    flex-direction: column;
  }

  .topbar {
    display: flex;
    align-items: center;
    justify-content: space-between;
    gap: 16px;
    padding: 12px 24px;
    border-bottom: 1px solid var(--color-border);
    background: var(--color-surface);
  }

  .status {
    display: flex;
    align-items: center;
    gap: 12px;
  }

  .controller {
    color: var(--color-text-muted);
    font-size: 12px;
  }

  select {
    font: inherit;
    font-size: 12px;
    color: var(--color-text);
    background: var(--color-surface);
    border: 1px solid var(--color-border);
    border-radius: 6px;
    padding: 4px 6px;
  }

  .bad {
    color: var(--color-critical);
  }

  main {
    flex: 1;
    padding: 24px;
    max-width: 1200px;
    width: 100%;
    margin: 0 auto;
  }
</style>
