<script lang="ts">
  import { onMount, type Snippet } from 'svelte';
  import { afterNavigate } from '$app/navigation';
  import { page } from '$app/state';
  import { controllerHealth, startHealthMonitor } from '$lib/health/index.svelte';
  import Button from '$lib/components/buttons/Button.svelte';
  import Banner from '$lib/components/feedback/Banner.svelte';
  import Toaster from '$lib/components/feedback/Toaster.svelte';
  import Breadcrumbs from '$lib/components/navigation/Breadcrumbs.svelte';
  import LanguageSwitcher from '$lib/components/navigation/LanguageSwitcher.svelte';
  import NavGroup from '$lib/components/navigation/NavGroup.svelte';
  import ThemeToggle from '$lib/components/navigation/ThemeToggle.svelte';
  import NavItem from '$lib/components/navigation/NavItem.svelte';
  import Sidebar from '$lib/components/navigation/Sidebar.svelte';
  import TopBar from '$lib/components/navigation/TopBar.svelte';
  import StatusDot from '$lib/components/status/StatusDot.svelte';
  import { t, type MessageKey } from '$lib/i18n/index.svelte';
  import {
    activeOperation,
    operationsState,
    refreshOperations
  } from '$lib/state/operations.svelte';
  import { startClock } from '$lib/state/clock.svelte';
  import { refreshShell } from '$lib/state/shell';
  import { refreshUntil, startPolling } from '$lib/state/polling';
  import { profilesState, refreshProfiles } from '$lib/state/profiles.svelte';
  import { endpointsState, refreshEndpoints } from '$lib/state/proxy-endpoints.svelte';
  import { refreshRuntimes, runtimeState } from '$lib/state/runtime.svelte';
  import { dismissUnconfirmed, unconfirmed } from '$lib/state/unconfirmed.svelte';
  import type { IconName } from '$lib/components/icons';

  let { children }: { children: Snippet } = $props();

  const controller = controllerHealth();

  type Section = { href: string; icon: IconName; label: MessageKey };

  const groups: { label?: MessageKey; sections: Section[] }[] = [
    { sections: [{ href: '/', icon: 'layout-dashboard', label: 'overview.title' }] },
    {
      label: 'nav.resources',
      sections: [
        { href: '/runtimes', icon: 'server', label: 'runtimes.title' },
        { href: '/endpoints', icon: 'shuffle', label: 'endpoints.title' },
        { href: '/tunnels', icon: 'lock', label: 'tunnels.title' },
        { href: '/profiles', icon: 'route', label: 'profiles.title' },
        { href: '/operations', icon: 'list', label: 'operations.title' }
      ]
    },
    {
      label: 'nav.observe',
      sections: [
        { href: '/topology', icon: 'network', label: 'topology.title' },
        { href: '/traffic', icon: 'activity', label: 'traffic.title' },
        { href: '/ip-intelligence', icon: 'globe', label: 'ip.title' },
        { href: '/activity', icon: 'file', label: 'activity.title' }
      ]
    }
  ];

  const sections = groups.flatMap((group) => group.sections);

  const current = $derived(sections.find((section) => section.href === page.url.pathname));

  // The pages share one scrolling area: a new page starts at its top.
  let content: HTMLElement | undefined;

  afterNavigate(({ type, from, to }) => {
    if (type !== 'enter' && from?.url?.pathname !== to?.url?.pathname) {
      content?.scrollTo({ top: 0, left: 0 });
    }
  });

  onMount(() => {
    const stops = [
      startClock(),
      startHealthMonitor(),
      startPolling(refreshShell),
      refreshUntil(
        () => {
          const routes = profilesState();
          const runtimes = runtimeState();
          const operations = operationsState();
          const endpoints = endpointsState();
          return Boolean(
            routes.routes?.observed_at &&
            runtimes.status?.observed_at &&
            endpoints.view?.observed_at &&
            !endpoints.error &&
            operations.loaded &&
            !operations.error
          );
        },
        () => {
          const reads = [refreshProfiles(), refreshRuntimes(), refreshEndpoints()];
          if (operationsState().error) reads.push(refreshOperations(true));
          return Promise.all(reads);
        }
      )
    ];
    return () => stops.forEach((stop) => stop());
  });
</script>

<div class="app">
  <Sidebar>
    {#each groups as group, index (index)}
      <NavGroup label={group.label ? t(group.label) : undefined}>
        {#each group.sections as section (section.href)}
          <NavItem
            icon={section.icon}
            label={t(section.label)}
            href={section.href}
            active={section === current}
            count={section.href === '/operations' && activeOperation() ? 1 : undefined}
          />
        {/each}
      </NavGroup>
    {/each}
  </Sidebar>

  <div class="main">
    <TopBar>
      <Breadcrumbs items={current ? [{ label: t(current.label) }] : []} />
      {#snippet actions()}
        <p class="controller" role="status">
          {#if controller.health}
            <StatusDot tone="success" />
            {t('app.controller', {
              version: controller.health.version,
              platform: controller.health.platform,
              mode: controller.health.mode
            })}
          {:else if controller.error}
            <StatusDot tone="critical" />
            {t('app.controllerUnavailable')} · {controller.error.code}
          {:else}
            <StatusDot tone="neutral" pulse />
            {t('app.connecting')}
          {/if}
        </p>
        <LanguageSwitcher />
        <ThemeToggle />
      {/snippet}
    </TopBar>

    {#if unconfirmed.shown}
      <div class="unconfirmed">
        <Banner tone="warning" title={t('state.unconfirmed.title')}>
          <p>{t('state.unconfirmed.body')}</p>
          {#snippet actions()}
            <Button size="sm" variant="ghost" onclick={dismissUnconfirmed}
              >{t('common.dismiss')}</Button
            >
          {/snippet}
        </Banner>
      </div>
    {/if}

    <main class="content" bind:this={content}>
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

  .unconfirmed {
    flex: 0 0 auto;
    padding: 12px 28px 0;
  }

  .content {
    flex: 1 1 auto;
    min-height: 0;
    overflow: auto;
    scrollbar-gutter: stable;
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
