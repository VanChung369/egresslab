<script lang="ts">
  import { goto, replaceState } from '$app/navigation';
  import { page } from '$app/state';
  import Button from '$lib/components/buttons/Button.svelte';
  import Card from '$lib/components/data/Card.svelte';
  import KeyValueList from '$lib/components/data/KeyValueList.svelte';
  import Table from '$lib/components/data/Table.svelte';
  import Tabs from '$lib/components/data/Tabs.svelte';
  import EmptyState from '$lib/components/feedback/EmptyState.svelte';
  import ErrorBanner from '$lib/components/feedback/ErrorBanner.svelte';
  import Icon from '$lib/components/icons/Icon.svelte';
  import Loading from '$lib/components/feedback/Loading.svelte';
  import SearchInput from '$lib/components/inputs/SearchInput.svelte';
  import Drawer from '$lib/components/overlays/Drawer.svelte';
  import Menu, { type MenuPoint } from '$lib/components/overlays/Menu.svelte';
  import MenuItem from '$lib/components/overlays/MenuItem.svelte';
  import Modal from '$lib/components/overlays/Modal.svelte';
  import Lifecycle from '$lib/components/patterns/Lifecycle.svelte';
  import StageStrip from '$lib/components/patterns/StageStrip.svelte';
  import { lifecycleState, type LifecycleState } from '$lib/components/patterns/lifecycle';
  import Badge from '$lib/components/status/Badge.svelte';
  import StatusDot from '$lib/components/status/StatusDot.svelte';
  import PageHeader from '$lib/features/PageHeader.svelte';
  import RoutesNotice from '$lib/features/RoutesNotice.svelte';
  import { codeText, idLength, routeTone, shortId } from '$lib/features/presentation';
  import { formatDateTime, t } from '$lib/i18n/index.svelte';
  import { openAddWireGuard, openCreateProxy, openImportOpenVpn } from '$lib/state/modals.svelte';
  import {
    activeOperation,
    mutationsLocked,
    routeSettling,
    submit
  } from '$lib/state/operations.svelte';
  import { preferences } from '$lib/state/preferences.svelte';
  import {
    profileName,
    profileRoute,
    profilesState,
    readRoutes,
    refreshProfiles,
    routeStateOf,
    type ProfileRoute
  } from '$lib/state/profiles.svelte';
  import { runtimeLabel } from '$lib/state/runtime.svelte';
  import { servedFor } from '$lib/state/proxy-endpoints.svelte';
  import { operationKind } from '$lib/types/operations';
  import {
    routeKind,
    routeSupported,
    supportsMonitoredConnect,
    supportsRouteConnect,
    transportOf
  } from '$lib/types/profile';
  import { toApiError, type ApiError } from '$lib/api/errors';
  import { isMonitoredRoute, labState, routeState, type ManagedTunnel } from '$lib/types/routes';

  const profiles = profilesState();
  const prefs = preferences();
  type TunnelRow = ManagedTunnel & { imported?: boolean };

  const routes = $derived(readRoutes());
  const rank = $derived(new Map(profiles.profiles.map((profile, index) => [profile.id, index])));
  const byProfile = (a: { profile_id: string }, b: { profile_id: string }) =>
    (rank.get(a.profile_id) ?? Infinity) - (rank.get(b.profile_id) ?? Infinity);
  const tunnels = $derived.by(() => {
    const rows = new Map<string, TunnelRow>();
    for (const tunnel of routes?.tunnels ?? []) {
      if (tunnel.state !== routeState.disconnected) rows.set(tunnel.profile_id, tunnel);
    }
    const existing = new Map(profiles.profiles.map((profile) => [profile.id, profile]));
    for (const entry of (routes?.tunnel_imports ?? []).toReversed()) {
      const profile = existing.get(entry.profile_id);
      if (!profile || rows.has(profile.id)) continue;
      if (Boolean(entry.stage_role) !== (profile.route?.topology === 'double_hop')) continue;
      if (profile.preferred_runtime_id && profile.preferred_runtime_id !== entry.runtime_id)
        continue;
      rows.set(profile.id, {
        profile_id: profile.id,
        runtime_id: entry.runtime_id,
        desired_topology: profile.route?.topology ?? 'single_hop',
        state: routeStateOf(profile.id),
        imported: true
      });
    }
    return [...rows.values()].sort(byProfile);
  });
  const reservations = $derived([...(routes?.reservations ?? [])].sort(byProfile));

  const readyCount = $derived(
    tunnels.filter((tunnel) => displayedRouteState(tunnel) === routeState.ready).length
  );
  const monitoredCount = $derived(tunnels.filter(monitoredRoute).length);
  const attentionCount = $derived(
    tunnels.filter(
      (tunnel) => displayedRouteState(tunnel) === routeState.attention && !monitoredRoute(tunnel)
    ).length
  );
  const importedCount = $derived(tunnels.filter((tunnel) => tunnel.imported).length);

  type TunnelTab = 'overview' | 'routing' | 'verification';
  let selectedProfile = $state<string>();
  let focusedId = $state<string>();
  let currentTab = $state<TunnelTab>('overview');
  let search = $state('');
  let handledUrl: URL | undefined;
  let disconnecting = $state<TunnelRow>();
  let reconnecting = $state(false);
  let actionError = $state<ApiError | null>(null);
  let context = $state<{ id: string; point: MenuPoint }>();

  $effect(() => {
    const url = page.url;
    if (url === handledUrl) return;
    const newParam = url.searchParams.get('new');
    if (newParam === 'wireguard') {
      handledUrl = url;
      replaceState('/tunnels', page.state);
      openAddWireGuard();
    } else if (newParam === 'openvpn') {
      handledUrl = url;
      replaceState('/tunnels', page.state);
      openImportOpenVpn();
    } else {
      const profile = url.searchParams.get('profile');
      if (profile && tunnels.some((tunnel) => tunnel.profile_id === profile)) {
        handledUrl = url;
        replaceState('/tunnels', page.state);
        inspect(profile);
      }
    }
  });

  const selected = $derived(tunnels.find((tunnel) => tunnel.profile_id === selectedProfile));
  const focused = $derived(
    selected ??
      tunnels.find((tunnel) => tunnel.profile_id === focusedId) ??
      tunnels.find((tunnel) => tunnel.state === routeState.attention) ??
      tunnels[0]
  );
  const displayed = $derived(
    tunnels.filter((tunnel) =>
      [
        profileName(tunnel.profile_id),
        tunnel.namespace,
        runtimeLabel(tunnel.runtime_id),
        profileRoute(tunnel.profile_id).reservation?.egress_ipv4
      ].some((value) => value?.toLowerCase().includes(search.trim().toLowerCase()))
    )
  );
  const tabs = $derived(
    (['overview', 'routing', 'verification'] as const).map((value) => ({
      value,
      label: t(`tunnels.details.${value}`)
    }))
  );

  function inspect(profileId: string, tab: TunnelTab = 'overview'): void {
    focusedId = profileId;
    selectedProfile = profileId;
    currentTab = tab;
  }

  function handleRowClick(event: MouseEvent, profileId: string): void {
    const target = event.target as HTMLElement | null;
    if (target?.closest('button, a, input, label, [role="menu"]')) return;
    inspect(profileId);
  }

  async function connect(tunnel: TunnelRow): Promise<void> {
    const profile = profiles.profiles.find((item) => item.id === tunnel.profile_id);
    if (!tunnel.runtime_id || !profile || mutationsLocked() || !supportsRouteConnect(profile.route))
      return;
    const kind = supportsMonitoredConnect(profile.route)
      ? operationKind.connectMonitoredRoute
      : operationKind.connectProfile;
    actionError = null;
    try {
      await submit({
        kind,
        profile_id: tunnel.profile_id,
        runtime_id: tunnel.runtime_id
      });
    } catch (error) {
      actionError = toApiError(error);
    }
  }

  function supportsConnect(tunnel: TunnelRow): boolean {
    const profile = profiles.profiles.find((item) => item.id === tunnel.profile_id);
    return Boolean(profile && supportsRouteConnect(profile.route));
  }

  function displayedRouteState(tunnel: TunnelRow) {
    return routeSettling(tunnel.profile_id) ? routeState.unknown : routeStateOf(tunnel.profile_id);
  }

  function monitoredRoute(tunnel: TunnelRow): boolean {
    const profile = profiles.profiles.find((item) => item.id === tunnel.profile_id);
    return (
      !profiles.profilesError &&
      !routeSettling(tunnel.profile_id) &&
      isMonitoredRoute(tunnel, profile)
    );
  }

  function topologyLabel(profileId: string): string {
    const profile = profiles.profiles.find((item) => item.id === profileId);
    return profile ? t(`profiles.route.${routeKind(profile.route)}`) : t('common.empty');
  }

  function transportLabel(profileId: string): string {
    const profile = profiles.profiles.find((item) => item.id === profileId);
    return profile ? t(`profiles.transport.${transportOf(profile.route)}`) : t('common.empty');
  }

  function checkHealth(profileId: string): void {
    inspect(profileId, 'verification');
    void refreshProfiles();
  }

  function confirmRouteAction(tunnel: TunnelRow, reconnect = false): void {
    reconnecting = reconnect;
    disconnecting = tunnel;
  }

  async function applyRouteAction(): Promise<void> {
    const tunnel = disconnecting;
    if (!tunnel || mutationsLocked() || servedFor(tunnel.profile_id)) return;
    const kind = reconnecting ? operationKind.reconnectProfile : operationKind.disconnectProfile;
    disconnecting = undefined;
    actionError = null;
    try {
      await submit({ kind, profile_id: tunnel.profile_id });
    } catch (error) {
      actionError = toApiError(error);
    }
  }

  function lifecycle(tunnel: TunnelRow, route: ProfileRoute) {
    const reached = [
      tunnel.imported || tunnel.lab_state === labState.tunnelConfigured,
      tunnel.lab_state !== undefined,
      tunnel.lab_state === labState.tunnelConfigured,
      route.reservation !== undefined,
      route.lease?.prepared === true && route.lease?.monitor_healthy === true
    ];
    const labels = [
      t('tunnels.imported'),
      t('tunnels.step.lab'),
      t('tunnels.step.tunnel'),
      t('tunnels.step.reserved'),
      t('tunnels.step.monitor')
    ];
    const busy = activeOperation()?.profile_id === tunnel.profile_id;
    const next = reached.indexOf(false);

    return labels.map((label, index) => {
      let state: LifecycleState = lifecycleState.pending;
      if (reached[index]) state = lifecycleState.done;
      else if (index === next)
        state = busy
          ? lifecycleState.current
          : displayedRouteState(tunnel) === routeState.attention && !monitoredRoute(tunnel)
            ? lifecycleState.failed
            : lifecycleState.pending;
      return { label, state };
    });
  }
</script>

<PageHeader title={t('tunnels.title')} description={t('tunnels.description')}>
  {#snippet actions()}
    <Button icon="refresh" onclick={() => void refreshProfiles()}>{t('common.refresh')}</Button>
    <Button icon="upload" onclick={openImportOpenVpn}>
      {t('tunnels.importOpenVpn')}
    </Button>
    <Button variant="primary" icon="plus" onclick={openAddWireGuard}>
      {t('tunnels.addWireGuard')}
    </Button>
  {/snippet}
</PageHeader>

<RoutesNotice />

{#if actionError}<ErrorBanner error={actionError} />{/if}

{#if focused}
  {@const tunnel = focused}
  <Card title={t('tunnels.lifecycle')}>
    {#snippet actions()}
      <Button size="sm" icon="lock" onclick={() => inspect(tunnel.profile_id)}>
        {t('tunnels.import.openTunnel')}
      </Button>
    {/snippet}
    <div class="tunnel-summary">
      <div class="tunnel-chips">
        {#each tunnels as item (item.profile_id)}
          <button
            type="button"
            class:chosen={item.profile_id === tunnel.profile_id}
            aria-pressed={item.profile_id === tunnel.profile_id}
            onclick={() => {
              focusedId = item.profile_id;
              selectedProfile = undefined;
            }}
          >
            {profileName(item.profile_id)}
          </button>
        {/each}
      </div>
      <Lifecycle
        label={profileName(tunnel.profile_id)}
        steps={lifecycle(tunnel, profileRoute(tunnel.profile_id))}
      />
    </div>
  </Card>
{/if}

{#if !profiles.loaded}
  <Card>
    <Loading label={t('tunnels.loading')} />
  </Card>
{:else}
  <div class="summary-strip">
    <span class="sum-item">
      <StatusDot tone="success" />
      <span class="text-secondary">{t('routes.state.ready')}</span>
      <strong class="text-tabular">{readyCount}</strong>
    </span>
    {#if monitoredCount > 0}
      <span class="sum-item">
        <StatusDot tone="info" />
        <span class="text-secondary">{t('routes.state.monitored')}</span>
        <strong class="text-tabular">{monitoredCount}</strong>
      </span>
    {/if}
    <span class="sum-item">
      <StatusDot tone="critical" />
      <span class="text-secondary">{t('routes.state.attention')}</span>
      <strong class="text-tabular">{attentionCount}</strong>
    </span>
    <span class="sum-item">
      <StatusDot tone="neutral" />
      <span class="text-secondary">{t('tunnels.imported')}</span>
      <strong class="text-tabular">{importedCount}</strong>
    </span>
    <span class="sum-item">
      <StatusDot tone="accent" />
      <span class="text-secondary">{t('tunnels.reservations.title')}</span>
      <strong class="text-tabular">{reservations.length}</strong>
    </span>
    <span class="observed text-caption">
      {#if profiles.routes?.observed_at}
        {t('tunnels.observedAt', { time: formatDateTime(profiles.routes.observed_at) })}
      {:else}
        {t('tunnels.notObserved')}
      {/if}
    </span>
  </div>

  {#if !routes && !tunnels.length}
    <Card>
      <EmptyState icon="network" title={t('tunnels.unread')} />
    </Card>
  {:else if tunnels.length === 0}
    <Card>
      <EmptyState icon="network" title={t('tunnels.empty')}>
        {#snippet actions()}
          <Button variant="primary" icon="plus" onclick={openAddWireGuard}>
            {t('tunnels.addWireGuard')}
          </Button>
          <Button icon="upload" onclick={openImportOpenVpn}>
            {t('tunnels.importOpenVpn')}
          </Button>
        {/snippet}
      </EmptyState>
    </Card>
  {:else}
    <Card title={t('tunnels.title')} count={tunnels.length} flush>
      {#snippet actions()}
        <SearchInput
          bind:value={search}
          placeholder={t('tunnels.search')}
          aria-label={t('tunnels.search')}
        />
      {/snippet}
      {#if displayed.length}
        <Table label={t('tunnels.title')} compact={prefs.density === 'compact'} interactive>
          <thead>
            <tr>
              <th>{t('tunnels.import.name')}</th>
              <th>{t('tunnels.runtime')}</th>
              <th>{t('profiles.route')}</th>
              <th>{t('tunnels.reservedIp')}</th>
              <th>{t('tunnels.labState')}</th>
              <th><span class="visually-hidden">{t('common.actions')}</span></th>
            </tr>
          </thead>
          <tbody>
            {#each displayed as tunnel (tunnel.profile_id)}
              {@const route = profileRoute(tunnel.profile_id)}
              {@const state = displayedRouteState(tunnel)}
              {@const monitored = monitoredRoute(tunnel)}
              {@const stages = lifecycle(tunnel, route).map((s) => s.state)}
              <tr
                class:open={selectedProfile === tunnel.profile_id}
                onclick={(event) => handleRowClick(event, tunnel.profile_id)}
                oncontextmenu={(event) => {
                  event.preventDefault();
                  context = {
                    id: tunnel.profile_id,
                    point: { x: event.clientX, y: event.clientY }
                  };
                }}
              >
                <td>
                  <button
                    class="resource-title"
                    type="button"
                    onclick={() => inspect(tunnel.profile_id)}
                  >
                    <strong>{profileName(tunnel.profile_id)}</strong>
                    <span
                      class="text-code-small text-muted"
                      title={tunnel.namespace ?? tunnel.profile_id}
                    >
                      {tunnel.namespace ?? shortId(tunnel.profile_id)}
                    </span>
                  </button>
                </td>
                <td>{runtimeLabel(tunnel.runtime_id)}</td>
                <td class="wrap">
                  <div class="status-stack">
                    <Badge tone={monitored ? 'info' : routeTone[state]}>
                      {t(
                        monitored
                          ? 'routes.state.monitored'
                          : tunnel.imported && state === routeState.disconnected
                            ? 'tunnels.imported'
                            : `routes.state.${state}`
                      )}
                    </Badge>
                    <span class="text-caption">{topologyLabel(tunnel.profile_id)}</span>
                    <StageStrip {stages} label={profileName(tunnel.profile_id)} />
                  </div>
                </td>
                <td class="text-code">{route.reservation?.egress_ipv4 ?? t('common.empty')}</td>
                <td class="text-code">{tunnel.lab_state ?? t('common.empty')}</td>
                <td>
                  <div class="row-actions">
                    {#if tunnel.imported && state === routeState.disconnected}
                      <Button
                        size="sm"
                        variant="primary"
                        icon="plug"
                        disabled={mutationsLocked() ||
                          !tunnel.runtime_id ||
                          !supportsConnect(tunnel)}
                        title={supportsConnect(tunnel)
                          ? undefined
                          : t('tunnels.doubleHopUnavailable')}
                        onclick={() => void connect(tunnel)}>{t('profiles.connect')}</Button
                      >
                    {:else if state === routeState.ready || state === routeState.attention}
                      <Button
                        size="sm"
                        icon="unplug"
                        disabled={mutationsLocked() || Boolean(servedFor(tunnel.profile_id))}
                        onclick={() => confirmRouteAction(tunnel)}
                        >{t('profiles.disconnect')}</Button
                      >
                    {/if}
                    <Menu
                      label={t('common.actions')}
                      align="end"
                      contextPoint={context?.id === tunnel.profile_id ? context.point : undefined}
                    >
                      {#snippet trigger(props)}
                        <Button
                          {...props}
                          size="sm"
                          icon="more-horizontal"
                          label={t('common.actions')}
                        />
                      {/snippet}
                      <MenuItem icon="lock" onselect={() => inspect(tunnel.profile_id)}>
                        {t('tunnels.details.overview')}
                      </MenuItem>
                      {#if tunnel.imported && state === routeState.disconnected}
                        <MenuItem
                          icon="plug"
                          disabled={mutationsLocked() ||
                            !tunnel.runtime_id ||
                            !supportsConnect(tunnel)}
                          title={supportsConnect(tunnel)
                            ? undefined
                            : t('tunnels.doubleHopUnavailable')}
                          onselect={() => void connect(tunnel)}
                          >{t('tunnels.import.connect')}</MenuItem
                        >
                      {:else if state === routeState.ready || state === routeState.attention}
                        <MenuItem
                          icon="unplug"
                          disabled={mutationsLocked() || Boolean(servedFor(tunnel.profile_id))}
                          onselect={() => confirmRouteAction(tunnel)}
                          >{t('profiles.disconnect')}</MenuItem
                        >
                      {/if}
                      {#if state === routeState.ready}
                        <MenuItem
                          icon="refresh"
                          disabled={mutationsLocked() || Boolean(servedFor(tunnel.profile_id))}
                          onselect={() => confirmRouteAction(tunnel, true)}
                          >{t('tunnels.reconnect')}</MenuItem
                        >
                      {/if}
                      <MenuItem icon="activity" onselect={() => checkHealth(tunnel.profile_id)}
                        >{t('tunnels.checkHealth')}</MenuItem
                      >
                      {#if route.reservation}
                        {@const reservationId = route.reservation.id}
                        <MenuItem
                          icon="globe"
                          onselect={() =>
                            void goto(
                              `/ip-intelligence?reservation=${encodeURIComponent(reservationId)}`
                            )}>{t('tunnels.exitIntelligence')}</MenuItem
                        >
                      {/if}
                      <MenuItem
                        icon="network"
                        onselect={() =>
                          void goto(`/topology?profile=${encodeURIComponent(tunnel.profile_id)}`)}
                      >
                        {t('topology.title')}
                      </MenuItem>
                    </Menu>
                  </div>
                </td>
              </tr>
            {/each}
          </tbody>
        </Table>
      {:else}
        <EmptyState icon="search" title={t('tunnels.noMatches')} />
      {/if}
    </Card>
  {/if}

  <Card
    title={t('tunnels.reservations.title')}
    count={routes ? reservations.length : undefined}
    flush
  >
    {#if !routes}
      <EmptyState icon="globe" title={t('tunnels.unread')} />
    {:else if reservations.length === 0}
      <EmptyState icon="globe" title={t('tunnels.reservations.empty')} />
    {:else}
      <Table label={t('tunnels.reservations.title')} compact={prefs.density === 'compact'}>
        <thead>
          <tr>
            <th>{t('tunnels.reservedIp')}</th>
            <th>{t('tunnels.profile')}</th>
            <th>{t('tunnels.runtime')}</th>
            <th>{t('tunnels.namespace')}</th>
            <th>{t('tunnels.generation')}</th>
            <th>{t('tunnels.reservations.reservedAt')}</th>
          </tr>
        </thead>
        <tbody>
          {#each reservations as hold (hold.id)}
            <tr>
              <td class="text-code" title={hold.id}>{hold.egress_ipv4}</td>
              <td title={hold.profile_id}>{profileName(hold.profile_id)}</td>
              <td title={hold.runtime_id}>{runtimeLabel(hold.runtime_id)}</td>
              <td class="text-code">{hold.namespace}</td>
              <td class="text-code" title={hold.generation}>
                {shortId(hold.generation, idLength.generation)}
              </td>
              <td><time datetime={hold.reserved_at}>{formatDateTime(hold.reserved_at)}</time></td>
            </tr>
          {/each}
        </tbody>
      </Table>
    {/if}
  </Card>
{/if}

{#if selected}
  {@const tunnel = selected}
  {@const route = profileRoute(tunnel.profile_id)}
  {@const state = displayedRouteState(tunnel)}
  {@const monitored = monitoredRoute(tunnel)}
  <Drawer
    open
    icon="shield-check"
    iconTone="success"
    title={profileName(tunnel.profile_id)}
    subtitle={tunnel.namespace ?? tunnel.profile_id}
    onclose={() => (selectedProfile = undefined)}
  >
    {#snippet badge()}
      <Badge tone={monitored ? 'info' : routeTone[state]}>
        {t(
          monitored
            ? 'routes.state.monitored'
            : tunnel.imported && state === routeState.disconnected
              ? 'tunnels.imported'
              : `routes.state.${state}`
        )}
      </Badge>
    {/snippet}
    {#snippet header()}
      <Lifecycle label={t('tunnels.lifecycle')} steps={lifecycle(tunnel, route)} />
      <Tabs {tabs} bind:value={currentTab} label={t('tunnels.title')} />
    {/snippet}
    {#if currentTab === 'overview'}
      <KeyValueList
        items={[
          { label: t('tunnels.runtime'), value: runtimeLabel(tunnel.runtime_id) },
          { label: t('profiles.routeType'), value: topologyLabel(tunnel.profile_id) },
          {
            label: t('tunnels.namespace'),
            value: tunnel.namespace ?? t('common.empty'),
            mono: true
          },
          {
            label: t('tunnels.generation'),
            value: tunnel.generation ?? t('common.empty'),
            mono: true
          },
          { label: t('tunnels.labState'), value: tunnel.lab_state ?? t('common.empty'), mono: true }
        ]}
      />
    {:else if currentTab === 'routing'}
      <KeyValueList
        items={[
          {
            label: t('tunnels.reservedIp'),
            value: route.reservation?.egress_ipv4 ?? t('common.empty'),
            mono: true
          },
          {
            label: t('profiles.routeType'),
            value:
              tunnel.observed_topology === 'double_hop'
                ? t('profiles.route.double_hop')
                : tunnel.observed_topology === 'single_hop'
                  ? t('profiles.route.single_hop')
                  : t('common.empty')
          },
          { label: t('profiles.transport'), value: transportLabel(tunnel.profile_id) },
          {
            label: t('profiles.lease'),
            value: route.lease?.prepared
              ? t('profiles.lease.prepared')
              : t('profiles.lease.notPrepared')
          }
        ]}
      />
    {:else}
      <KeyValueList
        items={[
          {
            label: t('profiles.route'),
            value: t(monitored ? 'routes.state.monitored' : `routes.state.${state}`)
          },
          {
            label: t('diagnostics.observedAt'),
            value: profiles.routes?.observed_at
              ? formatDateTime(profiles.routes.observed_at)
              : t('common.empty')
          },
          {
            label: t('tunnels.monitor'),
            value: route.lease?.monitor_healthy
              ? t('profiles.monitor.healthy')
              : route.lease?.prepared
                ? t('profiles.monitor.unhealthy')
                : t('common.empty')
          },
          {
            label: t('tunnels.diagnostics'),
            value: tunnel.error_code ? codeText(tunnel.error_code) : t('common.empty')
          }
        ]}
      />
    {/if}
    {#snippet footer()}
      <div class="footer-primary">
        {#if tunnel.imported && state === routeState.disconnected}
          <Button
            variant="primary"
            icon="plug"
            disabled={mutationsLocked() || !tunnel.runtime_id || !supportsConnect(tunnel)}
            title={supportsConnect(tunnel) ? undefined : t('tunnels.doubleHopUnavailable')}
            onclick={() => void connect(tunnel)}>{t('tunnels.import.connect')}</Button
          >
        {:else if state === routeState.ready || state === routeState.attention}
          <Button
            variant="danger"
            icon="unplug"
            disabled={mutationsLocked() || Boolean(servedFor(tunnel.profile_id))}
            onclick={() => confirmRouteAction(tunnel)}>{t('profiles.disconnect')}</Button
          >
        {/if}
        {#if state === routeState.ready}
          <Button
            icon="refresh"
            disabled={mutationsLocked() || Boolean(servedFor(tunnel.profile_id))}
            onclick={() => confirmRouteAction(tunnel, true)}>{t('tunnels.reconnect')}</Button
          >
        {/if}
        <Button icon="activity" onclick={() => checkHealth(tunnel.profile_id)}
          >{t('tunnels.checkHealth')}</Button
        >
      </div>
      <div class="footer-links">
        <a
          class="resource-link"
          href={`/profiles?profile=${encodeURIComponent(tunnel.profile_id)}`}
        >
          <Icon name="route" size={14} />
          {t('profiles.details')}
        </a>
        <a
          class="resource-link"
          href={`/topology?profile=${encodeURIComponent(tunnel.profile_id)}`}
        >
          <Icon name="network" size={14} />
          {t('topology.title')}
        </a>
        {#if profiles.profiles.some((profile) => profile.id === tunnel.profile_id && routeSupported(profile.route))}
          <button
            type="button"
            class="resource-link"
            onclick={() => openCreateProxy(tunnel.profile_id)}
          >
            <Icon name="plus" size={14} />
            {t('endpoints.create')}
          </button>
        {/if}
        {#if route.reservation}
          <a
            class="resource-link"
            href={`/ip-intelligence?reservation=${encodeURIComponent(route.reservation.id)}`}
          >
            <Icon name="globe" size={14} />
            {t('tunnels.exitIntelligence')}
          </a>
        {/if}
      </div>
    {/snippet}
  </Drawer>
{/if}

<Modal
  open={disconnecting !== undefined}
  tone="critical"
  icon={reconnecting ? 'refresh' : 'unplug'}
  title={t(reconnecting ? 'tunnels.reconnectTitle' : 'profiles.disconnectTitle', {
    name: disconnecting ? profileName(disconnecting.profile_id) : ''
  })}
  description={t(reconnecting ? 'tunnels.reconnectBody' : 'profiles.disconnectBody')}
  onclose={() => (disconnecting = undefined)}
>
  {#snippet footer()}
    <Button onclick={() => (disconnecting = undefined)}>{t('common.cancel')}</Button>
    <Button
      variant={reconnecting ? 'primary' : 'danger'}
      disabled={mutationsLocked() || Boolean(disconnecting && servedFor(disconnecting.profile_id))}
      onclick={() => void applyRouteAction()}
    >
      {t(reconnecting ? 'tunnels.reconnect' : 'profiles.disconnect')}
    </Button>
  {/snippet}
</Modal>

<style>
  .summary-strip {
    display: flex;
    align-items: center;
    gap: 20px;
    flex-wrap: wrap;
  }

  .sum-item {
    display: inline-flex;
    align-items: center;
    gap: 8px;
    font-size: 13px;
  }

  .observed {
    margin-left: auto;
  }

  .tunnel-summary {
    display: grid;
    gap: 16px;
  }

  .tunnel-chips,
  .row-actions {
    display: flex;
    align-items: center;
    flex-wrap: wrap;
    gap: 8px;
  }

  .tunnel-chips button {
    background: var(--color-surface-sunken);
    color: var(--color-text-secondary);
    padding: 3px 10px;
    border: 1px solid var(--color-border);
    border-radius: var(--radius-control);
    cursor: pointer;
  }

  .tunnel-chips button.chosen {
    color: var(--color-text);
    background: var(--color-accent-background);
    border-color: var(--color-accent-border);
  }

  .status-stack {
    display: flex;
    flex-direction: column;
    align-items: flex-start;
    gap: 6px;
  }

  .resource-title {
    display: grid;
    gap: 1px;
    padding: 0;
    border: 0;
    background: none;
    color: inherit;
    text-align: left;
    cursor: pointer;
  }

  .resource-title:hover strong {
    text-decoration: underline;
    text-underline-offset: 2px;
  }

  .footer-primary,
  .footer-links {
    display: flex;
    flex-wrap: wrap;
    align-items: center;
    gap: 8px;
    width: 100%;
  }

  .resource-link {
    display: inline-flex;
    align-items: center;
    gap: 6px;
    height: 30px;
    padding: 0 10px;
    border: 1px solid var(--color-border-strong);
    border-radius: var(--radius-control);
    background: var(--color-surface);
    color: var(--color-text-secondary);
    font-size: 12.5px;
    font-weight: 500;
    text-decoration: none;
    white-space: nowrap;
    cursor: pointer;
  }

  .resource-link:hover {
    color: var(--color-text);
    background: var(--color-hover);
    border-color: var(--color-text-muted);
    text-decoration: none;
  }
</style>
