<script lang="ts">
  import { onMount, type Snippet } from 'svelte';
  import { toApiError, type ApiError } from '$lib/api/errors';
  import { getHealth } from '$lib/api/services/health';
  import type { Health } from '$lib/types/health';
  import Toaster from '$lib/components/feedback/Toaster.svelte';
  import Breadcrumbs from '$lib/components/navigation/Breadcrumbs.svelte';
  import LanguageSwitcher from '$lib/components/navigation/LanguageSwitcher.svelte';
  import NavGroup from '$lib/components/navigation/NavGroup.svelte';
  import ThemeToggle from '$lib/components/navigation/ThemeToggle.svelte';
  import NavItem from '$lib/components/navigation/NavItem.svelte';
  import Sidebar from '$lib/components/navigation/Sidebar.svelte';
  import TopBar from '$lib/components/navigation/TopBar.svelte';
  import StatusDot from '$lib/components/status/StatusDot.svelte';
  import { t } from '$lib/i18n/index.svelte';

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

<div class="app">
  <Sidebar>
    <NavGroup>
      <NavItem icon="server" label={t('runtimes.title')} href="/" active />
    </NavGroup>
  </Sidebar>

  <div class="main">
    <TopBar>
      <Breadcrumbs items={[{ label: t('runtimes.title') }]} />
      {#snippet actions()}
        <p class="controller" role="status">
          {#if health}
            <StatusDot tone="success" />
            {t('app.controller', {
              version: health.version,
              platform: health.platform,
              mode: health.mode
            })}
          {:else if error}
            <StatusDot tone="critical" />
            {t('app.controllerUnavailable')} · {error.code}
          {:else}
            <StatusDot tone="neutral" pulse />
            {t('app.connecting')}
          {/if}
        </p>
        <LanguageSwitcher />
        <ThemeToggle />
      {/snippet}
    </TopBar>

    <main class="content">
      <div class="page">
        {@render children()}
      </div>
    </main>
  </div>
</div>

<Toaster />

<style>
  .app {
    display: flex;
    height: 100vh;
    min-height: 640px;
    overflow: hidden;
    background: var(--color-background);
  }

  .main {
    position: relative;
    display: flex;
    flex-direction: column;
    flex: 1 1 auto;
    min-width: 0;
    min-height: 0;
  }

  .content {
    flex: 1 1 auto;
    min-height: 0;
    overflow: auto;
  }

  .page {
    display: flex;
    flex-direction: column;
    gap: var(--space-lg);
    max-width: 1680px;
    padding: 24px 28px 48px;
  }

  .controller {
    display: flex;
    align-items: center;
    gap: 8px;
    color: var(--color-text-secondary);
    font-size: 12px;
  }

  @media (max-width: 1240px) {
    .page {
      padding: 20px 20px 40px;
    }
  }
</style>
