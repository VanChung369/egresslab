<script lang="ts">
  import { onMount, untrack } from 'svelte';
  import { goto, replaceState } from '$app/navigation';
  import { page } from '$app/state';
  import Button from '$lib/components/buttons/Button.svelte';
  import Card from '$lib/components/data/Card.svelte';
  import KeyValueList from '$lib/components/data/KeyValueList.svelte';
  import Tabs from '$lib/components/data/Tabs.svelte';
  import Banner from '$lib/components/feedback/Banner.svelte';
  import EmptyState from '$lib/components/feedback/EmptyState.svelte';
  import ErrorBanner from '$lib/components/feedback/ErrorBanner.svelte';
  import Loading from '$lib/components/feedback/Loading.svelte';
  import Icon from '$lib/components/icons/Icon.svelte';
  import Drawer from '$lib/components/overlays/Drawer.svelte';
  import Menu, { type MenuPoint } from '$lib/components/overlays/Menu.svelte';
  import MenuItem from '$lib/components/overlays/MenuItem.svelte';
  import MenuSeparator from '$lib/components/overlays/MenuSeparator.svelte';
  import Modal from '$lib/components/overlays/Modal.svelte';
  import CheckRow from '$lib/components/patterns/CheckRow.svelte';
  import Guarantees from '$lib/components/patterns/Guarantees.svelte';
  import Badge from '$lib/components/status/Badge.svelte';
  import Tag from '$lib/components/status/Tag.svelte';
  import type { Tone } from '$lib/components/tone';
  import { toApiError, type ApiError } from '$lib/api/errors';
  import PageHeader from '$lib/features/PageHeader.svelte';
  import RoutesNotice from '$lib/features/RoutesNotice.svelte';
  import {
    codeText,
    endpointTone,
    operationTone,
    routeTone,
    shortId,
    stepText
  } from '$lib/features/presentation';
  import { t } from '$lib/i18n/index.svelte';
  import { openCreateProxy, openProfileEditor } from '$lib/state/modals.svelte';
  import { startPolling } from '$lib/state/polling';
  import {
    activeOperation,
    latestFor,
    latestStageFor,
    mutationsLocked,
    profileRecovering,
    recoveryFor,
    routeSettling,
    submit
  } from '$lib/state/operations.svelte';
  import {
    profileRoute,
    profilesState,
    refreshProfiles,
    routeStateOf,
    type ProfileRoute
  } from '$lib/state/profiles.svelte';
  import {
    endpointsFor,
    endpointsState,
    isServed,
    refreshEndpoints,
    servedFor,
    shownState
  } from '$lib/state/proxy-endpoints.svelte';
  import {
    endpointRecoveryAllowsStart,
    policiesState,
    policyFor,
    refreshPolicies
  } from '$lib/state/recovery-policies.svelte';
  import { refreshRuntimes, runtimeLabel, runtimeState } from '$lib/state/runtime.svelte';
  import { isUnfinished, operationKind, operationStatus } from '$lib/types/operations';
  import {
    routeKind,
    routeSupported,
    supportsAutomaticRecovery,
    supportsMonitoredConnect,
    supportsRouteConnect,
    topologyOf,
    transportOf,
    type RoutingProfile
  } from '$lib/types/profile';
  import {
    isMonitoredRoute,
    routeState,
    topologyChanged,
    type RouteState
  } from '$lib/types/routes';

  const profiles = profilesState();
  const runtimes = runtimeState();
  const policies = policiesState();
  const endpoints = endpointsState();
  type DetailsTab = 'overview' | 'routing' | 'firewall' | 'dns';
  let detailId = $state<string>();
  let context = $state<{ id: string; point: MenuPoint }>();
  let handledUrl: URL | undefined;
  let detailsTab = $state<DetailsTab>('overview');
  const details = $derived(profiles.profiles.find((profile) => profile.id === detailId));
  $effect(() => {
    const url = page.url;
    if (url === handledUrl) return;
    if (url.searchParams.get('new') === '1') {
      handledUrl = url;
      replaceState('/profiles', page.state);
      untrack(() => openProfileEditor());
      return;
    }
    const id = url.searchParams.get('profile');
    if (id && profiles.profiles.some((profile) => profile.id === id)) {
      handledUrl = url;
      replaceState('/profiles', page.state);
      detailId = id;
      detailsTab = 'overview';
    }
  });
  const detailsTabs = $derived(
    (['overview', 'routing', 'firewall', 'dns'] as const).map((value) => ({
      value,
      label: t(`profiles.details.${value}`)
    }))
  );

  onMount(() => startPolling(refreshPolicies));

  let disconnecting = $state<RoutingProfile | null>(null);
  let unbinding = $state<RoutingProfile | null>(null);
  let deleting = $state<RoutingProfile | null>(null);
  let actionError = $state<{ profileId: string; error: ApiError } | null>(null);

  const runtimeOptions = $derived(
    (runtimes.config?.runtimes ?? []).map((r) => ({ value: r.id, label: runtimeLabel(r.id) }))
  );
  const running = $derived(activeOperation());

  function bindingOf(profileId: string) {
    return runtimes.config?.bindings.find((b) => b.profile_id === profileId);
  }

  // Delete is offered once the bindings and every endpoint are read, and while no lab or hold is
  // seen. An unread route (no reservation authority, say) is left to the controller's checks.
  function deletable(profileId: string): boolean {
    const read =
      runtimes.config !== null &&
      !runtimes.configError &&
      endpoints.view !== null &&
      !endpoints.view.error_code &&
      !endpoints.error;
    return (
      read &&
      bindingOf(profileId) === undefined &&
      endpointsFor(profileId).length === 0 &&
      routeStateOf(profileId) !== routeState.ready &&
      routeStateOf(profileId) !== routeState.attention
    );
  }

  function trusted(id: string | undefined): string | undefined {
    return runtimeOptions.some((option) => option.value === id) ? id : undefined;
  }

  // A bound profile connects only on its runtime, and only while that runtime is trusted.
  function runtimeFor(profileId: string): string | undefined {
    const binding = bindingOf(profileId);
    if (binding) return trusted(binding.runtime_id);
    const preferred = profiles.profiles.find((p) => p.id === profileId)?.preferred_runtime_id;
    return preferred ? trusted(preferred) : runtimeOptions[0]?.value;
  }

  function openCreate(): void {
    openProfileEditor();
  }

  function openDetails(profile: RoutingProfile, tab: DetailsTab = 'overview'): void {
    detailId = profile.id;
    detailsTab = tab;
  }

  function endpointLink(profileId: string, endpointId?: string): string {
    const query = new URLSearchParams({ profile: profileId });
    if (endpointId) query.set('endpoint', endpointId);
    else query.set('new', '1');
    return `/endpoints?${query}`;
  }

  async function act(profileId: string, run: () => Promise<unknown>): Promise<void> {
    actionError = null;
    try {
      await run();
    } catch (error) {
      actionError = { profileId, error: toApiError(error) };
    }
  }

  function connect(profile: RoutingProfile): void {
    const runtimeId = runtimeFor(profile.id);
    if (!runtimeId || !supportsRouteConnect(profile.route)) return;
    const kind = supportsMonitoredConnect(profile.route)
      ? operationKind.connectMonitoredRoute
      : operationKind.connectProfile;
    void act(profile.id, () => submit({ kind, profile_id: profile.id, runtime_id: runtimeId }));
  }

  function confirmDisconnect(): void {
    const profile = disconnecting;
    disconnecting = null;
    if (!profile) return;
    void act(profile.id, () =>
      submit({ kind: operationKind.disconnectProfile, profile_id: profile.id })
    );
  }

  function confirmUnbind(): void {
    const profile = unbinding;
    unbinding = null;
    if (!profile) return;
    void act(profile.id, () =>
      submit({ kind: operationKind.unbindProfile, profile_id: profile.id })
    );
  }

  function confirmDelete(): void {
    const profile = deleting;
    deleting = null;
    if (!profile) return;
    void act(profile.id, () =>
      submit({ kind: operationKind.deleteProfile, profile_id: profile.id })
    );
  }

  function startEndpoints(profile: RoutingProfile): void {
    if (routeStateOf(profile.id) !== routeState.ready || !endpointRecoveryAllowsStart(profile))
      return;
    void act(profile.id, () =>
      submit({ kind: operationKind.startProfileEndpoints, profile_id: profile.id })
    );
  }

  function stopEndpoints(profile: RoutingProfile): void {
    void act(profile.id, () =>
      submit({ kind: operationKind.stopProfileEndpoints, profile_id: profile.id })
    );
  }

  function recoveryText(profile: RoutingProfile): string {
    const policy = policyFor(profile.id);
    if (!policy) return policies.error ? t('profiles.recovery.unavailable') : t('common.empty');
    if (!policy.enabled) return t('profiles.recovery.off');
    if (!policy.same_ip) return t('profiles.recovery.on', { count: policy.max_attempts });
    return t(
      supportsMonitoredConnect(profile.route)
        ? 'profiles.recovery.onSameExitIp'
        : 'profiles.recovery.onSameIp',
      { count: policy.max_attempts }
    );
  }

  function refresh(): void {
    void refreshProfiles();
    void refreshRuntimes();
    void refreshEndpoints();
    void refreshPolicies();
  }

  // An unread route shows no guarantee, green or not.
  function guarantees(route: ProfileRoute, state: RouteState, monitored: boolean) {
    const read = state !== routeState.unknown;
    const unknown = t('routes.state.unknown');
    const prepared = route.lease?.prepared === true;
    const healthy = route.lease?.monitor_healthy === true;
    return [
      {
        label: t('profiles.isolation'),
        value:
          state === routeState.ready && route.tunnel?.namespace
            ? t('profiles.isolated')
            : t('common.empty'),
        detail: route.tunnel?.namespace,
        tone: (state === routeState.ready && route.tunnel?.namespace
          ? 'success'
          : 'neutral') as Tone,
        icon: 'layers' as const
      },
      {
        label: t('tunnels.title'),
        value: t(monitored ? 'routes.state.monitored' : `routes.state.${state}`),
        tone: monitored ? ('info' as const) : routeTone[state],
        icon: 'lock' as const
      },
      {
        label: t('profiles.egress'),
        value: !read ? unknown : (route.reservation?.egress_ipv4 ?? t('profiles.egress.none')),
        tone: (read && route.reservation ? 'success' : 'neutral') as Tone,
        icon: 'globe' as const
      },
      {
        label: t('profiles.enforcement'),
        value: !read
          ? unknown
          : prepared
            ? t('profiles.lease.prepared')
            : t('profiles.lease.notPrepared'),
        detail: prepared
          ? t(healthy ? 'profiles.monitor.healthy' : 'profiles.monitor.unhealthy')
          : undefined,
        tone: (read && prepared ? (healthy ? 'success' : 'warning') : 'neutral') as Tone,
        icon: 'shield-check' as const
      }
    ];
  }
</script>

<PageHeader title={t('profiles.title')} description={t('profiles.description')}>
  {#snippet actions()}
    <Button icon="refresh" onclick={refresh}>{t('common.refresh')}</Button>
    <Button icon="plus" variant="primary" onclick={openCreate}>{t('profiles.create')}</Button>
  {/snippet}
</PageHeader>

<Card>
  <div class="policy">
    <div class="detail-section">
      <h3>{t('profiles.routeRequirements')}</h3>
      <p class="text-secondary">{t('profiles.routeRequirementsBody')}</p>
    </div>
    <div class="policy-checks">
      {#each [{ icon: 'layers', label: t('profiles.isolation'), description: t('profiles.requirement.isolation') }, { icon: 'lock', label: t('tunnels.title'), description: t('profiles.requirement.tunnel') }, { icon: 'globe', label: t('profiles.uniqueIp'), description: t('profiles.requirement.egress') }, { icon: 'shield-check', label: t('profiles.enforcement'), description: t('profiles.requirement.enforcement') }] as check (check.label)}
        <div>
          <strong
            ><Icon name={check.icon as 'layers' | 'lock' | 'globe' | 'shield-check'} size={14} />
            {check.label}</strong
          >
          <p class="text-caption">{check.description}</p>
        </div>
      {/each}
    </div>
  </div>
</Card>

{#if running}
  <Banner tone="info" icon="loader" title={t(`operations.kind.${running.kind}`)}>
    {t('profiles.operationRunning', { step: stepText(running.step) })}
  </Banner>
{/if}

{#if profiles.profilesError}
  <ErrorBanner error={profiles.profilesError} title={t('profiles.loadFailed')} />
{/if}
<RoutesNotice />

{#if !profiles.loaded}
  <Card>
    <Loading label={t('profiles.loading')} />
  </Card>
{:else if profiles.profiles.length === 0}
  {#if !profiles.profilesError}
    <Card>
      <EmptyState icon="route" title={t('profiles.empty')} />
    </Card>
  {/if}
{:else}
  <div class="grid">
    {#each profiles.profiles as profile (profile.id)}
      {@const route = profileRoute(profile.id)}
      {@const settling = routeSettling(profile.id)}
      {@const state = settling ? routeState.unknown : routeStateOf(profile.id)}
      {@const monitored =
        !settling && !profiles.profilesError && isMonitoredRoute(route.tunnel, profile)}
      {@const owned = endpointsFor(profile.id)}
      <Card
        tone={state === routeState.attention && !monitored ? 'critical' : undefined}
        oncontextmenu={(event) => {
          event.preventDefault();
          context = { id: profile.id, point: { x: event.clientX, y: event.clientY } };
        }}
      >
        {#snippet header()}
          <span class="resource-icon"><Icon name="route" /></span>
          <button type="button" class="profile-title" onclick={() => openDetails(profile)}>
            <strong>{profile.name}</strong>
            <span class="text-code-small text-muted" title={route.tunnel?.namespace ?? profile.id}
              >{route.tunnel?.namespace ?? shortId(profile.id)}</span
            >
          </button>
        {/snippet}
        {#snippet actions()}
          <Badge tone={monitored ? 'info' : routeTone[state]} busy={settling}
            >{t(monitored ? 'routes.state.monitored' : `routes.state.${state}`)}</Badge
          >
          {#if state === routeState.attention}
            <Button size="sm" icon="activity" onclick={() => openDetails(profile, 'routing')}>
              {t('profiles.diagnose')}
            </Button>
          {/if}
          <Menu
            label={t('common.actions')}
            align="end"
            contextPoint={context?.id === profile.id ? context.point : undefined}
          >
            {#snippet trigger(props)}
              <Button {...props} icon="more-horizontal" label={t('common.actions')} size="sm" />
            {/snippet}
            <MenuItem icon="route" onselect={() => openDetails(profile)}
              >{t('profiles.details')}</MenuItem
            >
            <MenuItem icon="sliders" onselect={() => openProfileEditor(profile)}
              >{t('profiles.edit')}</MenuItem
            >
            {#if state === routeState.disconnected && supportsRouteConnect(profile.route)}
              <MenuItem
                icon="plug"
                disabled={mutationsLocked() ||
                  !runtimeFor(profile.id) ||
                  Boolean(servedFor(profile.id))}
                onselect={() => connect(profile)}>{t('profiles.connect')}</MenuItem
              >
            {:else if state === routeState.ready || state === routeState.attention}
              <MenuItem
                icon="unplug"
                disabled={mutationsLocked() || Boolean(servedFor(profile.id))}
                onselect={() => (disconnecting = profile)}>{t('profiles.disconnect')}</MenuItem
              >
            {/if}
            {#if routeSupported(profile.route)}
              <MenuItem icon="plus" onselect={() => openCreateProxy(profile.id)}
                >{t('endpoints.create')}</MenuItem
              >
            {/if}
            <MenuItem
              icon="network"
              onselect={() => void goto(`/topology?profile=${encodeURIComponent(profile.id)}`)}
            >
              {t('topology.title')}
            </MenuItem>
            <MenuSeparator />
            <MenuItem
              icon="trash"
              danger
              disabled={mutationsLocked() || !deletable(profile.id)}
              onselect={() => (deleting = profile)}>{t('profiles.delete')}</MenuItem
            >
          </Menu>
        {/snippet}
        <div class="profile">
          <div class="route-summary">
            <span class="text-caption">{t('profiles.route')}</span>
            <Tag>{t(`profiles.route.${routeKind(profile.route)}`)}</Tag>
            <Icon name="arrow-right" size={14} />
            <span class="text-code">{route.reservation?.egress_ipv4 ?? t('common.empty')}</span>
            <span class="route-runtime text-caption">
              {t('profiles.wireguardOn', {
                runtime: runtimeFor(profile.id)
                  ? runtimeLabel(runtimeFor(profile.id) ?? '')
                  : t('profiles.unbound')
              })}
            </span>
          </div>
          <Guarantees items={guarantees(route, state, monitored)} />
          {#if actionError?.profileId === profile.id}
            <ErrorBanner error={actionError.error} title={t('profiles.actionFailed')} />
          {/if}
        </div>
        {#snippet footer()}
          <div class="endpoint-footer">
            <span class="text-caption"
              >{t('profiles.endpointsCount', {
                served: owned.filter(isServed).length,
                total: owned.length
              })}</span
            >
            {@render endpointLinks(profile, false)}
            {#if routeSupported(profile.route)}
              <button type="button" class="action-link" onclick={() => openCreateProxy(profile.id)}>
                <Icon name="plus" size={14} />
                {t('profiles.addEndpoint')}
              </button>
            {/if}
          </div>
        {/snippet}
      </Card>
    {/each}
  </div>
{/if}

{#snippet endpointLinks(profile: RoutingProfile, includeNames: boolean)}
  {#each endpointsFor(profile.id) as endpoint (endpoint.endpoint_id)}
    {@const state = shownState(endpoint)}
    <a
      class="endpoint-chip"
      href={endpointLink(profile.id, endpoint.endpoint_id)}
      title={endpoint.name}
    >
      <Badge tone={endpointTone[state]}>{t(`endpoints.state.${state}`)}</Badge>
      {#if includeNames}<span>{endpoint.name}</span>{/if}
      <span class="text-code-small">:{endpoint.port}</span>
    </a>
  {/each}
{/snippet}

{#if details}
  {@const profile = details}
  {@const route = profileRoute(profile.id)}
  {@const settling = routeSettling(profile.id)}
  {@const state = settling ? routeState.unknown : routeStateOf(profile.id)}
  {@const monitored =
    !settling && !profiles.profilesError && isMonitoredRoute(route.tunnel, profile)}
  {@const bound = bindingOf(profile.id)}
  {@const runtime = bound?.runtime_id ?? runtimeFor(profile.id)}
  {@const owned = endpointsFor(profile.id)}
  {@const served = owned.filter(isServed).length}
  {@const recovery = recoveryFor(profile.id)}
  {@const recovering = profileRecovering(profile.id)}
  {@const stage = latestStageFor(profile.id)}
  {@const last = latestFor(profile.id)}
  <Drawer
    open
    icon="route"
    iconTone="info"
    title={profile.name}
    subtitle={route.tunnel?.namespace ?? profile.id}
    onclose={() => (detailId = undefined)}
  >
    {#snippet badge()}
      <Badge tone={monitored ? 'info' : routeTone[state]} busy={settling}
        >{t(monitored ? 'routes.state.monitored' : `routes.state.${state}`)}</Badge
      >
    {/snippet}
    {#snippet header()}
      <Tabs tabs={detailsTabs} label={t('profiles.details')} bind:value={detailsTab} />
    {/snippet}
    {#if recovering}
      <Banner
        tone="warning"
        icon="loader"
        title={t('profiles.recovering', {
          step: recovery ? stepText(recovery.step) : t('profiles.recoveringDrain')
        })}
      >
        {t('profiles.recoveringBody')}
        {#if recovery?.attempt && recovery.attempt_limit}
          <p>
            {t('profiles.recovery.attemptBudget', {
              used: recovery.attempt,
              limit: recovery.attempt_limit
            })}
          </p>
        {/if}
      </Banner>
    {:else if route.tunnel?.error_code}
      <Banner tone="warning" title={t('profiles.diagnose')}
        >{codeText(route.tunnel.error_code)}</Banner
      >
    {/if}
    {#if topologyChanged(route.tunnel, topologyOf(profile.route))}
      <Banner tone="warning" title={t('profiles.route')}>{t('profiles.topologyChanged')}</Banner>
    {/if}
    {#if last && isUnfinished(last)}
      <Banner tone={operationTone(last.status)} title={t(`operations.status.${last.status}`)}>
        {t('profiles.lastUnfinished', { step: stepText(last.step) })}
      </Banner>
    {:else if last?.status === operationStatus.failed && last.error_code}
      <Banner tone="critical" title={t('profiles.lastFailed', { step: stepText(last.step) })}>
        {codeText(last.error_code)}
      </Banner>
    {/if}
    {#if actionError?.profileId === profile.id}
      <ErrorBanner error={actionError.error} title={t('profiles.actionFailed')} />
    {/if}

    {#if detailsTab === 'overview'}
      <section class="detail-section">
        <span class="text-overline">{t('profiles.routeRequirements')}</span>
        <div class="checks-list">
          {#each guarantees(route, state, monitored) as item (item.label)}
            <CheckRow
              status={item.tone === 'success'
                ? 'pass'
                : item.tone === 'warning'
                  ? 'warn'
                  : item.tone === 'critical'
                    ? 'fail'
                    : 'pending'}
              title={item.label}
              description={item.detail ? `${item.value} · ${item.detail}` : item.value}
            />
          {/each}
        </div>
        {#if monitored}
          <p class="text-secondary">{t('profiles.monitoredSummary')}</p>
        {/if}
      </section>
      <section class="detail-section">
        {#if !supportsAutomaticRecovery(profile.route) && policyFor(profile.id)?.enabled}
          <Banner tone="warning" title={t('profiles.recovery.unsupportedTitle')}>
            {t('profiles.recovery.unsupportedBody')}
          </Banner>
        {/if}
        <div class="ep-head">
          <span class="text-overline">{t('profiles.endpoints')}</span>
          {#if routeSupported(profile.route)}
            <button type="button" class="action-link" onclick={() => openCreateProxy(profile.id)}>
              <Icon name="plus" size={14} />
              {t('profiles.addEndpoint')}
            </button>
          {/if}
        </div>
        {#if owned.length === 0}
          <span class="text-caption">{t('endpoints.empty')}</span>
        {:else}
          <div class="options">
            {#each owned as endpoint (endpoint.endpoint_id)}
              {@const epState = shownState(endpoint)}
              <a class="endpoint-opt" href={endpointLink(profile.id, endpoint.endpoint_id)}>
                <span class="ep-copy">
                  <strong>{endpoint.name}</strong>
                  <span class="text-code-small text-muted">
                    {endpoint.listen_host}:{endpoint.port} · {endpoint.protocol}
                  </span>
                </span>
                <Badge tone={endpointTone[epState]}>{t(`endpoints.state.${epState}`)}</Badge>
              </a>
            {/each}
          </div>
        {/if}
      </section>
      <KeyValueList
        items={[
          { label: t('profiles.recovery'), value: recoveryText(profile) },
          {
            label: t('profiles.lastOperation'),
            value: last
              ? `${t(`operations.kind.${last.kind}`)} · ${t(`operations.status.${last.status}`)}`
              : t('common.empty')
          }
        ]}
      />
    {:else if detailsTab === 'routing'}
      <KeyValueList
        items={[
          { label: t('profiles.route'), value: t(`profiles.route.${routeKind(profile.route)}`) },
          {
            label: t('profiles.transport'),
            value: t(`profiles.transport.${transportOf(profile.route)}`)
          },
          {
            label: t('profiles.runtime'),
            value: runtime ? runtimeLabel(runtime) : t('profiles.unbound')
          },
          {
            label: t('profiles.namespace'),
            value: route.tunnel?.namespace ?? t('common.empty'),
            mono: true
          },
          {
            label: t('profiles.stage'),
            value: stage ? shortId(stage) : t('profiles.stage.atConnect'),
            mono: Boolean(stage)
          }
        ]}
      />
      {#if !routeSupported(profile.route)}
        <Banner tone="info" title={t('profiles.routeType')}>{t('profiles.routeUnsupported')}</Banner
        >
      {:else if state === routeState.unknown && !settling}
        <p class="text-secondary">{t('profiles.stateUnknown')}</p>
      {/if}
      {#if bound && !runtimeFor(profile.id)}
        <p class="text-secondary">{t('profiles.boundUntrusted')}</p>
      {/if}
      <div class="route-actions">
        <Button icon="sliders" onclick={() => openProfileEditor(profile, 'routing')}
          >{t('profiles.configureRoute')}</Button
        >
        {#if bound && state === routeState.disconnected}
          <Button
            icon="link"
            disabled={mutationsLocked() || served > 0}
            onclick={() => (unbinding = profile)}>{t('profiles.unbind')}</Button
          >
        {/if}
      </div>
    {:else if detailsTab === 'firewall'}
      <KeyValueList
        items={[
          { label: t('profiles.killSwitch'), value: t('profiles.required') },
          { label: t('profiles.uniqueIp'), value: t('profiles.required') },
          {
            label: t('profiles.lease'),
            value: route.lease?.prepared
              ? t('profiles.lease.prepared')
              : t('profiles.lease.notPrepared')
          },
          {
            label: t('profiles.monitor'),
            value: route.lease?.monitor_healthy ? t('profiles.monitor.healthy') : t('common.empty')
          }
        ]}
      />
    {:else}
      <KeyValueList
        items={[
          { label: t('profiles.dnsPolicy'), value: t('profiles.dnsThroughRoute') },
          { label: t('profiles.ipv6Policy'), value: t('profiles.ipv4ProxyOnly') }
        ]}
      />
    {/if}

    {#snippet footer()}
      {#if state === routeState.disconnected && supportsRouteConnect(profile.route)}
        <Button
          variant="primary"
          icon="plug"
          disabled={mutationsLocked() || !runtimeFor(profile.id) || served > 0}
          onclick={() => connect(profile)}
        >
          {t('profiles.connect')}
        </Button>
      {:else if state === routeState.ready || state === routeState.attention}
        <Button
          variant="danger"
          icon="unplug"
          disabled={mutationsLocked() || served > 0}
          onclick={() => (disconnecting = profile)}
        >
          {t('profiles.disconnect')}
        </Button>
      {/if}
      {#if served > 0}
        <Button icon="stop" disabled={mutationsLocked()} onclick={() => stopEndpoints(profile)}
          >{t('profiles.stopEndpoints')}</Button
        >
      {/if}
      {#if state === routeState.ready && served < owned.length}
        <Button
          icon="play"
          disabled={mutationsLocked() || recovering || !endpointRecoveryAllowsStart(profile)}
          onclick={() => startEndpoints(profile)}>{t('profiles.startEndpoints')}</Button
        >
      {/if}
      <Button icon="sliders" onclick={() => openProfileEditor(profile)}>{t('profiles.edit')}</Button
      >
      <a
        class="action-link drawer-link"
        href={`/topology?profile=${encodeURIComponent(profile.id)}`}
      >
        <Icon name="network" size={14} />
        {t('topology.title')}
      </a>
    {/snippet}
  </Drawer>
{/if}

<Modal
  open={disconnecting !== null}
  tone="critical"
  icon="unplug"
  title={t('profiles.disconnectTitle', { name: disconnecting?.name ?? '' })}
  description={t('profiles.disconnectBody')}
  onclose={() => (disconnecting = null)}
>
  {#snippet footer()}
    <Button onclick={() => (disconnecting = null)}>{t('common.cancel')}</Button>
    <Button variant="danger" disabled={mutationsLocked()} onclick={confirmDisconnect}
      >{t('profiles.disconnect')}</Button
    >
  {/snippet}
</Modal>

<Modal
  open={unbinding !== null}
  tone="warning"
  icon="link"
  title={t('profiles.unbindTitle', { name: unbinding?.name ?? '' })}
  description={t('profiles.unbindBody', {
    runtime: unbinding ? runtimeLabel(bindingOf(unbinding.id)?.runtime_id ?? '') : ''
  })}
  onclose={() => (unbinding = null)}
>
  {#snippet footer()}
    <Button onclick={() => (unbinding = null)}>{t('common.cancel')}</Button>
    <Button variant="primary" disabled={mutationsLocked()} onclick={confirmUnbind}
      >{t('profiles.unbind')}</Button
    >
  {/snippet}
</Modal>

<Modal
  open={deleting !== null}
  tone="critical"
  icon="trash"
  title={t('profiles.deleteTitle', { name: deleting?.name ?? '' })}
  description={t('profiles.deleteBody')}
  onclose={() => (deleting = null)}
>
  {#snippet footer()}
    <Button onclick={() => (deleting = null)}>{t('common.cancel')}</Button>
    <Button variant="danger" disabled={mutationsLocked()} onclick={confirmDelete}
      >{t('profiles.delete')}</Button
    >
  {/snippet}
</Modal>

<style>
  .options {
    display: flex;
    flex-direction: column;
    gap: var(--space-sm);
  }

  .grid {
    display: grid;
    grid-template-columns: repeat(auto-fill, minmax(min(520px, 100%), 1fr));
    gap: var(--space-lg);
  }

  .profile {
    display: flex;
    flex-direction: column;
    gap: var(--space-md);
  }

  .resource-icon {
    display: grid;
    flex: none;
    place-items: center;
    width: 32px;
    height: 32px;
    border: 1px solid var(--color-info-border);
    border-radius: 8px;
    background: var(--color-info-background);
    color: var(--color-info);
  }

  .checks-list {
    display: flex;
    flex-direction: column;
  }

  .ep-head {
    display: flex;
    align-items: center;
    justify-content: space-between;
    gap: 8px;
  }

  .endpoint-opt {
    display: flex;
    align-items: center;
    justify-content: space-between;
    gap: 12px;
    padding: 9px 12px;
    border: 1px solid var(--color-border-strong);
    border-radius: var(--radius-node);
    background: var(--color-surface);
    color: var(--color-text);
    text-decoration: none;
  }

  .endpoint-opt:hover {
    border-color: var(--color-text-muted);
    text-decoration: none;
  }

  .ep-copy {
    display: flex;
    flex-direction: column;
    gap: 1px;
    min-width: 0;
  }

  .profile-title {
    display: grid;
    min-width: 0;
    gap: 2px;
    padding: 0;
    border: 0;
    background: none;
    color: var(--color-text);
    text-align: left;
    cursor: pointer;
  }

  .profile-title strong {
    font: var(--type-card-title);
  }
  .profile-title:hover strong {
    text-decoration: underline;
    text-underline-offset: 2px;
  }
  .endpoint-footer {
    display: flex;
    width: 100%;
    min-height: 28px;
    flex-wrap: wrap;
    align-items: center;
    gap: var(--space-sm);
  }

  .route-summary {
    display: flex;
    width: 100%;
    flex-wrap: wrap;
    align-items: center;
    gap: var(--space-sm);
  }

  .route-runtime,
  .endpoint-footer > .action-link {
    margin-inline-start: auto;
  }

  .detail-section {
    display: grid;
    gap: var(--space-sm);
  }

  .policy {
    display: grid;
    grid-template-columns: minmax(190px, 1fr) minmax(0, 3fr);
    gap: var(--space-lg);
    align-items: center;
  }
  .policy-checks {
    display: grid;
    grid-template-columns: repeat(4, minmax(0, 1fr));
    gap: 1px;
    border: 1px solid var(--color-border);
    border-radius: 9px;
    overflow: hidden;
    background: var(--color-border);
  }
  .policy-checks > div {
    display: grid;
    gap: 4px;
    align-content: start;
    padding: 9px 10px;
    background: var(--color-surface);
  }
  .policy-checks strong {
    display: flex;
    align-items: center;
    gap: 6px;
    font-size: 12px;
  }
  @media (max-width: 1080px) {
    .policy {
      grid-template-columns: 1fr;
    }
    .policy-checks {
      grid-template-columns: repeat(2, minmax(0, 1fr));
    }
  }

  .action-link,
  .endpoint-chip {
    display: inline-flex;
    align-items: center;
    gap: 6px;
    min-height: 28px;
    padding: 0 8px;
    border: 0;
    border-radius: var(--radius-control);
    background: transparent;
    color: var(--color-text-secondary);
    font-size: 12px;
    text-decoration: none;
    cursor: pointer;
  }

  .endpoint-chip,
  .drawer-link {
    border: 1px solid var(--color-border-strong);
    background: var(--color-surface);
  }

  .drawer-link {
    height: 30px;
    padding: 0 10px;
    font-size: 12.5px;
    font-weight: 500;
    margin-left: auto;
  }
  .action-link:hover,
  .endpoint-chip:hover {
    color: var(--color-text);
    background: var(--color-hover);
    text-decoration: none;
  }

  .detail-section h3 {
    font: var(--type-card-title);
  }

  .route-actions {
    display: flex;
    flex-wrap: wrap;
    align-items: center;
    gap: var(--space-sm);
  }
</style>
