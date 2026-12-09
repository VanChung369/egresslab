<script lang="ts">
  import { onMount, type Snippet } from 'svelte';
  import { afterNavigate, goto } from '$app/navigation';
  import { page } from '$app/state';
  import { controllerHealth, startHealthMonitor } from '$lib/health/index.svelte';
  import Button from '$lib/components/buttons/Button.svelte';
  import KeyValueList from '$lib/components/data/KeyValueList.svelte';
  import Icon from '$lib/components/icons/Icon.svelte';
  import type { IconName } from '$lib/components/icons';
  import Banner from '$lib/components/feedback/Banner.svelte';
  import EmptyState from '$lib/components/feedback/EmptyState.svelte';
  import Toaster from '$lib/components/feedback/Toaster.svelte';
  import Breadcrumbs from '$lib/components/navigation/Breadcrumbs.svelte';
  import HealthButton from '$lib/components/navigation/HealthButton.svelte';
  import LanguageSwitcher from '$lib/components/navigation/LanguageSwitcher.svelte';
  import NavGroup from '$lib/components/navigation/NavGroup.svelte';
  import NavItem from '$lib/components/navigation/NavItem.svelte';
  import Sidebar from '$lib/components/navigation/Sidebar.svelte';
  import TopBar from '$lib/components/navigation/TopBar.svelte';
  import Menu from '$lib/components/overlays/Menu.svelte';
  import MenuItem from '$lib/components/overlays/MenuItem.svelte';
  import MenuSeparator from '$lib/components/overlays/MenuSeparator.svelte';
  import Modal from '$lib/components/overlays/Modal.svelte';
  import OverflowTooltip from '$lib/components/overlays/OverflowTooltip.svelte';
  import Popover from '$lib/components/overlays/Popover.svelte';
  import { showModal } from '$lib/components/overlays/layers';
  import Kbd from '$lib/components/status/Kbd.svelte';
  import StatusDot from '$lib/components/status/StatusDot.svelte';
  import type { Tone } from '$lib/components/tone';
  import { incidentText, subjectText } from '$lib/features/observability';
  import ProfileEditorModal from '$lib/features/profiles/ProfileEditorModal.svelte';
  import CreateProxyWizard from '$lib/features/proxy-endpoints/CreateProxyWizard.svelte';
  import OpenVpnImportModal from '$lib/features/tunnels/OpenVpnImportModal.svelte';
  import WireGuardWizard from '$lib/features/tunnels/WireGuardWizard.svelte';
  import { t, type MessageKey } from '$lib/i18n/index.svelte';
  import { startClock } from '$lib/state/clock.svelte';
  import { eventsState } from '$lib/state/events.svelte';
  import {
    activeModal,
    closeModal,
    openAddWireGuard,
    openCreateProxy,
    openImportOpenVpn,
    openProfileEditor
  } from '$lib/state/modals.svelte';
  import { dashboard } from '$lib/state/observability.svelte';
  import {
    activeOperation,
    operationsState,
    refreshOperations
  } from '$lib/state/operations.svelte';
  import { refreshUntil, startPolling } from '$lib/state/polling';
  import { preferences } from '$lib/state/preferences.svelte';
  import { commandShortcutKey } from '$lib/state/platform';
  import { profilesState, readRoutes, refreshProfiles } from '$lib/state/profiles.svelte';
  import { endpointsState, refreshEndpoints } from '$lib/state/proxy-endpoints.svelte';
  import {
    observation,
    refreshRuntimes,
    runtimeLabel,
    runtimeState
  } from '$lib/state/runtime.svelte';
  import { refreshShell } from '$lib/state/shell';
  import {
    routeHealthKnown,
    shownIncidents,
    startTopBarPolling,
    topBarHealth
  } from '$lib/state/top-bar';
  import { dismissUnconfirmed, unconfirmed } from '$lib/state/unconfirmed.svelte';
  import { theme, toggleTheme } from '$lib/theme/index.svelte';
  import { incidentLevel } from '$lib/types/dashboard';
  import { eventLevel } from '$lib/types/events';
  import { observedStatus } from '$lib/types/runtime-status';

  let { children }: { children: Snippet } = $props();

  const controller = controllerHealth();
  const runtime = runtimeState();
  const profiles = profilesState();
  const endpoints = endpointsState();
  const events = eventsState();
  const dash = dashboard.state;
  const prefs = preferences();
  const modal = $derived(activeModal());

  let commandOpen = $state(false);
  let commandSearch = $state('');
  let commandIndex = $state(0);
  let statusOpen = $state(false);
  let commandInput = $state<HTMLInputElement>();
  let commandScrim = $state<HTMLDivElement>();
  let commandDialog = $state<HTMLDialogElement>();
  const paletteId = $props.id();
  const optionId = (index: number) => `${paletteId}-option-${index}`;

  type Section = { href: string; icon: IconName; label: MessageKey };

  const groups: { label?: MessageKey; sections: Section[] }[] = [
    { sections: [{ href: '/', icon: 'layout-dashboard', label: 'overview.title' }] },
    {
      label: 'nav.resources',
      sections: [
        { href: '/endpoints', icon: 'plug', label: 'endpoints.title' },
        { href: '/tunnels', icon: 'shield-check', label: 'tunnels.title' },
        { href: '/profiles', icon: 'route', label: 'profiles.title' }
      ]
    },
    {
      label: 'nav.observe',
      sections: [
        { href: '/topology', icon: 'network', label: 'topology.title' },
        { href: '/traffic', icon: 'activity', label: 'traffic.title' },
        { href: '/ip-intelligence', icon: 'globe', label: 'ip.title' },
        { href: '/activity', icon: 'list', label: 'activity.title' }
      ]
    },
    {
      label: 'nav.system',
      sections: [
        { href: '/runtimes', icon: 'server', label: 'runtimes.title' },
        { href: '/operations', icon: 'clock', label: 'operations.title' }
      ]
    }
  ];

  const sections = groups.flatMap((group) => group.sections);
  const allRoutes = [
    ...sections,
    { href: '/settings', icon: 'sliders' as const, label: 'settings.title' as const }
  ];
  const current = $derived(allRoutes.find((section) => section.href === page.url.pathname));

  const routes = $derived(readRoutes());
  const trustedRuntimes = $derived(runtime.config?.runtimes ?? []);
  const onlineRuntimes = $derived(
    trustedRuntimes.filter((item) => observation(item.id)?.status === observedStatus.online)
  );
  const recentErrors = $derived(
    events.items.filter((item) => item.level === eventLevel.error).length
  );
  const activeIncidents = $derived(shownIncidents(dash.view));
  const alertsKnown = $derived(routeHealthKnown(dash.view));

  const envTone = $derived<Tone>(
    controller.error
      ? 'critical'
      : trustedRuntimes.length === 0
        ? 'warning'
        : onlineRuntimes.length > 0
          ? 'success'
          : 'warning'
  );
  const envLabel = $derived(
    controller.error
      ? t('app.controllerUnavailable')
      : trustedRuntimes.length === 0
        ? t('app.noRuntimeConnected')
        : runtimeLabel(trustedRuntimes[0].id)
  );
  const envSub = $derived(
    controller.error
      ? controller.error.code
      : controller.health
        ? `${controller.health.version} · ${t('app.trustedRuntimes', { count: trustedRuntimes.length })}`
        : t('app.connecting')
  );

  const health = $derived(
    topBarHealth({
      controllerUnavailable: Boolean(controller.error),
      runtimesRead: runtime.config !== null,
      trustedRuntimes: trustedRuntimes.length,
      view: dash.view
    })
  );

  function navCount(href: string): { count?: number; tone?: 'warning' | 'critical' } {
    if (href === '/endpoints') return { count: endpoints.view?.items.length };
    if (href === '/tunnels') return { count: routes?.tunnels.length };
    if (href === '/profiles') return { count: profiles.profiles.length };
    if (href === '/ip-intelligence') return { count: routes?.reservations.length };
    if (href === '/activity' && recentErrors > 0) return { count: recentErrors, tone: 'critical' };
    if (href === '/runtimes') return { count: trustedRuntimes.length };
    if (href === '/operations' && activeOperation()) return { count: 1 };
    return {};
  }

  type CommandItem = {
    id: string;
    group: string;
    label: string;
    shortcut?: string;
    icon: IconName;
    run: () => void;
  };

  const commands = $derived.by(() => {
    const q = commandSearch.trim().toLowerCase();
    const list: CommandItem[] = [
      {
        id: 'act:endpoint',
        group: t('cmd.group.actions'),
        label: t('endpoints.create'),
        shortcut: 'Alt N',
        icon: 'plus',
        run: () => openCreateProxy()
      },
      {
        id: 'act:wg',
        group: t('cmd.group.actions'),
        label: t('tunnels.addWireGuard'),
        icon: 'shield-check',
        run: () => openAddWireGuard()
      },
      {
        id: 'act:ovpn',
        group: t('cmd.group.actions'),
        label: t('tunnels.importOpenVpn'),
        icon: 'upload',
        run: () => openImportOpenVpn()
      },
      {
        id: 'act:profile',
        group: t('cmd.group.actions'),
        label: t('profiles.create'),
        icon: 'route',
        run: () => openProfileEditor()
      },
      {
        id: 'act:theme',
        group: t('cmd.group.actions'),
        label: theme() === 'dark' ? t('theme.switchToLight') : t('theme.switchToDark'),
        shortcut: 'Alt T',
        icon: theme() === 'dark' ? 'sun' : 'moon',
        run: () => toggleTheme()
      },
      {
        id: 'act:status',
        group: t('cmd.group.actions'),
        label: t('app.systemStatus'),
        icon: 'gauge',
        run: () => (statusOpen = true)
      },
      ...allRoutes.map((section, index) => ({
        id: `nav:${section.href}`,
        group: t('cmd.group.goTo'),
        label: t(section.label),
        shortcut: index < 8 ? `Alt ${index + 1}` : undefined,
        icon: section.icon,
        run: () => void goto(section.href)
      })),
      ...(endpoints.view?.items ?? [])
        .filter((endpoint) => endpoint.name)
        .map((endpoint) => ({
          id: `ep:${endpoint.endpoint_id}`,
          group: t('endpoints.title'),
          label: endpoint.name,
          shortcut: `${endpoint.listen_host}:${endpoint.port}`,
          icon: 'plug' as const,
          run: () => void goto(`/endpoints?endpoint=${encodeURIComponent(endpoint.endpoint_id)}`)
        })),
      ...profiles.profiles.map((profile) => ({
        id: `rp:${profile.id}`,
        group: t('profiles.title'),
        label: profile.name,
        icon: 'route' as const,
        run: () => void goto(`/profiles?profile=${encodeURIComponent(profile.id)}`)
      }))
    ];
    return list
      .filter(
        (item) =>
          !q || `${item.label} ${item.group} ${item.shortcut ?? ''}`.toLowerCase().includes(q)
      )
      .slice(0, 28);
  });

  // The list can shrink under the palette while a poll lands: the choice stays on a listed command.
  const selectedCommand = $derived(Math.min(commandIndex, Math.max(0, commands.length - 1)));

  const groupedCommands = $derived.by(() => {
    const out: { group: string; items: { item: CommandItem; index: number }[] }[] = [];
    let currentGroup = '';
    commands.forEach((item, index) => {
      if (item.group !== currentGroup) {
        currentGroup = item.group;
        out.push({ group: currentGroup, items: [] });
      }
      out[out.length - 1].items.push({ item, index });
    });
    return out;
  });

  function openCommands(): void {
    commandSearch = '';
    commandIndex = 0;
    commandOpen = true;
  }

  function runCommand(item?: CommandItem): void {
    if (!item) return;
    commandOpen = false;
    item.run();
  }

  $effect(() => {
    if (!commandOpen || !commandScrim || !commandDialog || !commandInput) return;
    return showModal(commandScrim, commandDialog, () => (commandOpen = false), commandInput);
  });

  function handleShortcut(event: KeyboardEvent): void {
    if (event.defaultPrevented) return;
    const commandKey = (event.ctrlKey || event.metaKey) && event.key.toLowerCase() === 'k';
    if (document.querySelector('dialog[open][aria-modal="true"]')) {
      if (commandKey && commandOpen) event.preventDefault();
      return;
    }
    if (commandKey) {
      event.preventDefault();
      openCommands();
    } else if (event.altKey && !event.ctrlKey && !event.metaKey) {
      const target = event.target;
      if (
        target instanceof HTMLElement &&
        (target.isContentEditable || target.closest('input, textarea, select'))
      )
        return;
      const pages = [
        '/',
        '/endpoints',
        '/tunnels',
        '/profiles',
        '/topology',
        '/traffic',
        '/ip-intelligence',
        '/activity'
      ];
      const match = /^Digit([1-8])$/.exec(event.code);
      if (match) void goto(pages[Number(match[1]) - 1]);
      else if (event.code === 'KeyN') openCreateProxy();
      else if (event.code === 'KeyT') toggleTheme();
      else return;
      event.preventDefault();
    }
  }

  function commandKeydown(event: KeyboardEvent): void {
    const count = commands.length;
    if (!count) return;
    if (event.key === 'ArrowDown') commandIndex = (selectedCommand + 1) % count;
    else if (event.key === 'ArrowUp') commandIndex = (selectedCommand + count - 1) % count;
    else if (event.key === 'Enter') runCommand(commands[selectedCommand]);
    else return;
    event.preventDefault();
    document.getElementById(optionId(selectedCommand))?.scrollIntoView({ block: 'nearest' });
  }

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
      startTopBarPolling(),
      refreshUntil(
        () => {
          const r = profilesState();
          const rt = runtimeState();
          const ops = operationsState();
          const ep = endpointsState();
          return Boolean(
            r.routes?.observed_at &&
            rt.status?.observed_at &&
            ep.view?.observed_at &&
            !ep.error &&
            ops.loaded &&
            !ops.error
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

<svelte:window onkeydown={handleShortcut} />

<div class="app" style:--scale={Number(prefs.uiScale) / 100}>
  <Sidebar>
    {#snippet agent()}
      <a href="/runtimes" class="agent-box" aria-label={envLabel}>
        <StatusDot tone={envTone} pulse={Boolean(controller.error)} />
        <span class="agent-text">
          <span class="agent-label text-truncate">{envLabel}</span>
          <span class="text-caption text-truncate">{envSub}</span>
        </span>
        <Icon name="server" size={14} />
      </a>
    {/snippet}

    {#each groups as group, index (index)}
      <NavGroup label={group.label ? t(group.label) : undefined}>
        {#each group.sections as section (section.href)}
          {@const meta = navCount(section.href)}
          <NavItem
            icon={section.icon}
            label={t(section.label)}
            href={section.href}
            active={section === current}
            count={meta.count}
            countTone={meta.tone}
          />
        {/each}
      </NavGroup>
    {/each}

    {#snippet footer()}
      <ul class="foot-list">
        <NavItem
          icon="sliders"
          label={t('settings.title')}
          href="/settings"
          active={page.url.pathname === '/settings'}
        />
        <NavItem
          icon="gauge"
          label={t('app.systemStatus')}
          dotTone={envTone}
          onclick={() => (statusOpen = true)}
        />
        <NavItem
          icon={theme() === 'dark' ? 'moon' : 'sun'}
          label={theme() === 'dark' ? t('settings.theme.dark') : t('settings.theme.light')}
          shortcut="Alt T"
          onclick={toggleTheme}
        />
      </ul>
      <div class="lang-row">
        <LanguageSwitcher align="start" variant="nav" />
      </div>
    {/snippet}
  </Sidebar>

  <div class="main">
    <TopBar>
      <Breadcrumbs
        items={current
          ? [{ label: 'EgressLab', href: '/' }, { label: t(current.label) }]
          : [{ label: 'EgressLab' }]}
      />
      {#snippet actions()}
        <button
          type="button"
          class="cmdk-trigger"
          onclick={openCommands}
          aria-label={t('app.commands')}
        >
          <Icon name="search" size={16} />
          <span class="cmdk-text text-truncate">{t('app.commandSearch')}</span>
          <Kbd>{t(commandShortcutKey())}</Kbd>
        </button>

        <HealthButton
          tone={health.tone}
          label={t(health.key, { count: health.count ?? 0 })}
          onclick={() => (statusOpen = true)}
        />

        <Popover label={t('app.alerts')} align="end">
          {#snippet trigger(props)}
            <span class="bell-wrap">
              <Button {...props} variant="ghost" icon="bell" label={t('app.alerts')} />
              {#if activeIncidents.length > 0}
                <span class="bell-n" aria-hidden="true">{activeIncidents.length}</span>
              {/if}
            </span>
          {/snippet}
          <div class="alerts-pop">
            <div class="alerts-head">
              <strong>{t('app.alerts')}</strong>
              <span class="text-caption">
                {activeIncidents.length > 0 || alertsKnown
                  ? activeIncidents.length
                  : t('common.empty')}
              </span>
            </div>
            {#if activeIncidents.length > 0}
              <ul class="alerts-list">
                {#each activeIncidents.slice(0, 6) as incident, i (i)}
                  {@const sub = subjectText(incident)}
                  <li>
                    <Icon
                      name={incident.level === incidentLevel.error ? 'x-circle' : 'alert-triangle'}
                      size={16}
                    />
                    <div class="alerts-copy">
                      <strong>{incidentText(incident.code)}</strong>
                      {#if sub}<span class="text-caption">{sub}</span>{/if}
                    </div>
                  </li>
                {/each}
              </ul>
            {:else if alertsKnown}
              <EmptyState icon="shield-check" title={t('overview.attention.emptyTitle')} />
            {:else}
              <EmptyState icon="dashed-circle" title={t('app.healthUnknown')} />
            {/if}
            <div class="alerts-foot">
              <a href="/" class="alerts-link">{t('overview.title')}</a>
              <a href="/activity" class="alerts-link">{t('activity.title')}</a>
            </div>
          </div>
        </Popover>

        <Menu label={t('app.new')} align="end">
          {#snippet trigger(props)}
            <Button {...props} variant="primary" icon="plus">
              {t('app.new')}
              <Icon name="chevron-down" size={14} />
            </Button>
          {/snippet}
          <MenuItem icon="plug" onselect={() => openCreateProxy()}>
            {t('endpoints.create')}
          </MenuItem>
          <MenuItem icon="shield-check" onselect={openAddWireGuard}>
            {t('tunnels.addWireGuard')}
          </MenuItem>
          <MenuItem icon="upload" onselect={openImportOpenVpn}>
            {t('tunnels.importOpenVpn')}
          </MenuItem>
          <MenuSeparator />
          <MenuItem icon="route" onselect={() => openProfileEditor()}>
            {t('profiles.create')}
          </MenuItem>
          <MenuItem icon="server" onselect={() => void goto('/runtimes')}>
            {t('runtimes.title')}
          </MenuItem>
        </Menu>
      {/snippet}
    </TopBar>

    {#if unconfirmed.shown}
      <div class="unconfirmed">
        <Banner tone="warning" title={t('state.unconfirmed.title')}>
          <p>{t('state.unconfirmed.body')}</p>
          {#snippet actions()}
            <Button size="sm" variant="ghost" onclick={dismissUnconfirmed}>
              {t('common.dismiss')}
            </Button>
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

{#if commandOpen}
  <div class="cmd-scrim" bind:this={commandScrim}>
    <dialog
      class="cmd-panel"
      aria-modal="true"
      aria-label={t('app.commands')}
      bind:this={commandDialog}
    >
      <div class="cmd-in">
        <Icon name="search" size={18} />
        <input
          bind:this={commandInput}
          bind:value={commandSearch}
          oninput={() => (commandIndex = 0)}
          onkeydown={commandKeydown}
          placeholder={t('app.commandSearch')}
          aria-label={t('app.commandSearch')}
          role="combobox"
          aria-expanded={commands.length > 0}
          aria-controls="{paletteId}-list"
          aria-autocomplete="list"
          aria-activedescendant={commands.length > 0 ? optionId(selectedCommand) : undefined}
          autocomplete="off"
          spellcheck="false"
        />
        <Kbd>{t('app.escKey')}</Kbd>
      </div>
      {#if commands.length === 0}
        <EmptyState icon="search" title={t('app.noCommands')} />
      {/if}
      <div
        class="cmd-list"
        id="{paletteId}-list"
        role="listbox"
        aria-label={t('app.commands')}
        hidden={commands.length === 0}
      >
        {#each groupedCommands as group (group.group)}
          <div class="cmd-section" role="group" aria-label={group.group}>
            <div class="cmd-group text-overline" aria-hidden="true">{group.group}</div>
            {#each group.items as entry (entry.item.id)}
              <button
                type="button"
                tabindex="-1"
                id={optionId(entry.index)}
                class="cmd-item"
                class:current={entry.index === selectedCommand}
                role="option"
                aria-selected={entry.index === selectedCommand}
                onmousemove={() => (commandIndex = entry.index)}
                onclick={() => runCommand(entry.item)}
              >
                <Icon name={entry.item.icon} size={16} />
                <span class="cmd-label text-truncate">{entry.item.label}</span>
                {#if entry.item.shortcut}
                  <span class="text-code-small text-muted">{entry.item.shortcut}</span>
                {/if}
              </button>
            {/each}
          </div>
        {/each}
      </div>
      <div class="cmd-foot text-caption">
        <span><Kbd>↑</Kbd> <Kbd>↓</Kbd> {t('cmd.move')}</span>
        <span><Kbd>{t('app.enterKey')}</Kbd> {t('cmd.open')}</span>
        <span><Kbd>{t('app.escKey')}</Kbd> {t('common.close')}</span>
      </div>
    </dialog>
  </div>
{/if}

<Modal
  open={statusOpen}
  title={t('app.systemStatus')}
  description={t('app.systemStatusBody')}
  onclose={() => (statusOpen = false)}
>
  <KeyValueList
    items={[
      {
        label: t('app.controllerLabel'),
        value: controller.health
          ? t('app.controller', {
              version: controller.health.version,
              platform: controller.health.platform,
              mode: controller.health.mode
            })
          : controller.error
            ? `${t('app.controllerUnavailable')} · ${controller.error.code}`
            : t('app.connecting'),
        mono: Boolean(controller.health)
      },
      {
        label: t('runtimes.title'),
        value: t('app.trustedRuntimes', { count: trustedRuntimes.length })
      },
      {
        label: t('profiles.title'),
        value: String(profiles.profiles.length)
      },
      {
        label: t('endpoints.title'),
        value: String(endpoints.view?.items.length ?? 0)
      }
    ]}
  />
  {#snippet footer()}
    <Button
      icon="server"
      onclick={() => {
        statusOpen = false;
        void goto('/runtimes');
      }}>{t('runtimes.title')}</Button
    >
    <Button variant="primary" onclick={() => (statusOpen = false)}>{t('common.close')}</Button>
  {/snippet}
</Modal>

<CreateProxyWizard
  open={modal?.kind === 'proxy'}
  preferredProfileId={modal?.kind === 'proxy' ? modal.preferredProfileId : undefined}
  onclose={closeModal}
  oncreated={(id, tab) => {
    closeModal();
    void goto(`/endpoints?endpoint=${encodeURIComponent(id)}&tab=${tab}`);
  }}
  ontest={(id) => {
    closeModal();
    void goto(`/endpoints?endpoint=${encodeURIComponent(id)}&test=1`);
  }}
  oncredentials={(id) => {
    closeModal();
    void goto(`/endpoints?endpoint=${encodeURIComponent(id)}&credentials=1`);
  }}
/>

{#if modal?.kind === 'wireguard'}
  <WireGuardWizard
    onclose={closeModal}
    ondetails={(id) => {
      closeModal();
      void goto(`/tunnels?profile=${encodeURIComponent(id)}`);
    }}
  />
{/if}

<OpenVpnImportModal
  open={modal?.kind === 'openvpn'}
  onclose={closeModal}
  onwireguard={openAddWireGuard}
/>

<ProfileEditorModal
  open={modal?.kind === 'profile'}
  profile={modal?.kind === 'profile' ? modal.profile : undefined}
  initialStep={modal?.kind === 'profile' ? modal.step : undefined}
  onclose={closeModal}
/>

<Toaster />
<OverflowTooltip />

<style>
  .app {
    display: flex;
    height: calc(100vh / var(--scale, 1));
    min-height: 640px;
    overflow: hidden;
    background: var(--color-background);
    zoom: var(--scale, 1);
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
    gap: 20px;
    max-width: 1680px;
    padding: 24px 28px 48px;
  }

  .agent-box {
    display: flex;
    align-items: center;
    gap: 8px;
    width: calc(100% - 24px);
    margin: 4px 12px 6px;
    padding: 7px 10px;
    border-radius: 8px;
    border: 1px solid var(--color-border);
    background: transparent;
    color: var(--color-text-secondary);
    text-decoration: none;
  }

  .agent-box:hover {
    border-color: var(--color-border-strong);
    background: var(--color-hover);
    text-decoration: none;
  }

  .agent-text {
    display: flex;
    flex: 1 1 auto;
    flex-direction: column;
    min-width: 0;
  }

  .agent-label {
    font-size: 12.5px;
    font-weight: 500;
    color: var(--color-text);
  }

  .foot-list {
    display: flex;
    flex-direction: column;
    gap: 1px;
    margin: 0;
    padding: 0;
    list-style: none;
  }

  .lang-row {
    margin-top: 1px;
  }

  .cmdk-trigger {
    display: flex;
    align-items: center;
    gap: 8px;
    height: 34px;
    width: min(340px, 30vw);
    padding: 0 8px 0 10px;
    border-radius: 8px;
    border: 1px solid var(--color-border);
    background: var(--color-surface);
    color: var(--color-text-muted);
    cursor: pointer;
    text-align: left;
  }

  .cmdk-trigger:hover {
    border-color: var(--color-border-strong);
    color: var(--color-text-secondary);
  }

  .cmdk-text {
    flex: 1 1 auto;
    font-size: 13px;
  }

  .bell-wrap {
    position: relative;
    display: inline-flex;
  }

  .bell-n {
    position: absolute;
    top: 2px;
    right: 1px;
    min-width: 16px;
    height: 16px;
    padding: 0 4px;
    border-radius: 8px;
    background: var(--color-critical);
    color: var(--color-background);
    font-family: var(--font-mono);
    font-size: 10px;
    font-weight: 700;
    line-height: 1;
    display: grid;
    place-items: center;
    pointer-events: none;
  }

  .alerts-pop {
    width: 380px;
    max-width: calc(100vw - 48px);
    display: flex;
    flex-direction: column;
    gap: 8px;
  }

  .alerts-head {
    display: flex;
    align-items: center;
    justify-content: space-between;
    padding-bottom: 6px;
    border-bottom: 1px solid var(--color-border);
  }

  .alerts-list {
    list-style: none;
    margin: 0;
    padding: 0;
    display: flex;
    flex-direction: column;
    max-height: 280px;
    overflow: auto;
  }

  .alerts-list li {
    display: flex;
    align-items: flex-start;
    gap: 10px;
    padding: 8px 4px;
    border-bottom: 1px solid var(--color-border);
    color: var(--color-warning);
  }

  .alerts-list li:last-child {
    border-bottom: 0;
  }

  .alerts-copy {
    display: flex;
    flex-direction: column;
    gap: 2px;
    color: var(--color-text);
    font-size: 12.5px;
  }

  .alerts-foot {
    display: flex;
    justify-content: space-between;
    padding-top: 8px;
    border-top: 1px solid var(--color-border);
    font-size: 12.5px;
  }

  .alerts-link {
    color: var(--color-accent);
  }

  .cmd-scrim {
    position: fixed;
    inset: 0;
    z-index: var(--layer-modal);
    display: flex;
    align-items: flex-start;
    justify-content: center;
    padding: 12vh 24px 24px;
    background: var(--color-backdrop);
    animation: fade-in 0.15s ease-out;
  }

  .cmd-panel {
    position: static;
    margin: 0;
    padding: 0;
    color: inherit;
    width: min(640px, 100%);
    background: var(--color-surface);
    border: 1px solid var(--color-border-strong);
    border-radius: var(--radius-card);
    box-shadow: var(--shadow-floating);
    overflow: hidden;
    animation: pop-in 0.15s ease-out;
  }

  .cmd-in {
    display: flex;
    align-items: center;
    gap: 10px;
    padding: 0 16px;
    border-bottom: 1px solid var(--color-border);
    color: var(--color-text-muted);
  }

  .cmd-in input {
    height: 52px;
    width: 100%;
    border: 0;
    background: transparent;
    font-size: 15px;
    color: var(--color-text);
  }

  .cmd-in input:focus {
    box-shadow: none;
  }

  .cmd-list {
    max-height: 380px;
    overflow: auto;
    padding: 6px;
    display: flex;
    flex-direction: column;
    gap: 1px;
  }

  .cmd-list[hidden] {
    display: none;
  }

  .cmd-section {
    display: flex;
    flex-direction: column;
    gap: 1px;
  }

  .cmd-group {
    padding: 8px 10px 4px;
  }

  .cmd-item {
    display: flex;
    align-items: center;
    gap: 10px;
    height: 40px;
    width: 100%;
    padding: 0 10px;
    border: 0;
    border-radius: 7px;
    background: transparent;
    color: var(--color-text-secondary);
    text-align: left;
    cursor: pointer;
  }

  .cmd-item.current,
  .cmd-item:hover {
    background: var(--color-pressed);
    color: var(--color-text);
  }

  .cmd-label {
    flex: 1 1 auto;
  }

  .cmd-foot {
    display: flex;
    align-items: center;
    gap: 14px;
    padding: 8px 14px;
    border-top: 1px solid var(--color-border);
  }

  .cmd-foot span {
    display: inline-flex;
    align-items: center;
    gap: 4px;
  }

  @media (max-width: 1240px) {
    .page {
      padding: 20px 20px 40px;
    }
    .cmdk-trigger {
      width: auto;
    }
    .cmdk-text {
      display: none;
    }
  }

  @media (max-width: 760px) {
    .app {
      flex-direction: column;
      height: auto;
      min-height: 100vh;
      overflow: visible;
    }
    .content {
      overflow: visible;
    }
  }
</style>
