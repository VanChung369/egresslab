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
  import Field from '$lib/components/inputs/Field.svelte';
  import Fieldset from '$lib/components/inputs/Fieldset.svelte';
  import OptionCard from '$lib/components/inputs/OptionCard.svelte';
  import Select from '$lib/components/inputs/Select.svelte';
  import Switch from '$lib/components/inputs/Switch.svelte';
  import TextInput from '$lib/components/inputs/TextInput.svelte';
  import FormSteps from '$lib/components/navigation/FormSteps.svelte';
  import Drawer from '$lib/components/overlays/Drawer.svelte';
  import Menu, { type MenuPoint } from '$lib/components/overlays/Menu.svelte';
  import MenuItem from '$lib/components/overlays/MenuItem.svelte';
  import MenuSeparator from '$lib/components/overlays/MenuSeparator.svelte';
  import Modal from '$lib/components/overlays/Modal.svelte';
  import CheckRow from '$lib/components/patterns/CheckRow.svelte';
  import Guarantees from '$lib/components/patterns/Guarantees.svelte';
  import SettingRow from '$lib/components/patterns/SettingRow.svelte';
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
  import { startPolling } from '$lib/state/polling';
  import {
    activeOperation,
    importConfig,
    latestFor,
    latestImportFor,
    latestStageFor,
    mutationsLocked,
    operationsState,
    profileRecovering,
    recoveryFor,
    submit
  } from '$lib/state/operations.svelte';
  import {
    addProfile,
    changeProfile,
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
    policiesState,
    policyFor,
    refreshPolicies,
    savePolicy
  } from '$lib/state/recovery-policies.svelte';
  import {
    observation,
    refreshRuntimes,
    runtimeLabel,
    runtimeState
  } from '$lib/state/runtime.svelte';
  import { isUnfinished, operationKind, operationStatus } from '$lib/types/operations';
  import {
    nameLengthRange,
    routeKind,
    routeStageRoles,
    routeSupported,
    topologyOf,
    type RouteDefinition,
    type RouteKind,
    type RouteStageRole,
    type RoutingProfile
  } from '$lib/types/profile';
  import {
    defaultRecoveryPolicy,
    recoveryAttemptRange,
    type RecoveryPolicy
  } from '$lib/types/recovery-policies';
  import { routeState, topologyChanged, type RouteState } from '$lib/types/routes';
  import { observedStatus } from '$lib/types/runtime-status';

  const profiles = profilesState();
  const runtimes = runtimeState();
  const policies = policiesState();
  const endpoints = endpointsState();
  type DetailsTab = 'overview' | 'routing' | 'firewall' | 'dns';
  type EditorStep = 'basics' | 'routing' | 'recovery';
  let detailId = $state<string>();
  let context = $state<{ id: string; point: MenuPoint }>();
  let handledUrl: URL | undefined;
  let detailsTab = $state<DetailsTab>('overview');
  let editorStep = $state<EditorStep>('basics');
  const details = $derived(profiles.profiles.find((profile) => profile.id === detailId));
  $effect(() => {
    const url = page.url;
    if (url === handledUrl) return;
    if (url.searchParams.get('new') === '1') {
      handledUrl = url;
      replaceState('/profiles', page.state);
      untrack(() => openEditor());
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
  const editorSteps = $derived(
    (['basics', 'routing', 'recovery'] as const).map((value) => ({
      value,
      label: t(`profiles.editor.${value}`),
      description: t(`profiles.editor.${value}.hint`),
      disabled: saving
    }))
  );

  // Only this screen shows the policies: read here, not by the shell on every screen.
  onMount(() => startPolling(refreshPolicies));

  let editing = $state<RoutingProfile | null>(null);
  let creating = $state(false);
  let name = $state('');
  let routeType = $state<RouteKind>('single_hop');
  let preferredRuntime = $state('');
  let nameError = $state<ApiError | null>(null);
  let saving = $state(false);

  let disconnecting = $state<RoutingProfile | null>(null);
  let unbinding = $state<RoutingProfile | null>(null);
  let deleting = $state<RoutingProfile | null>(null);
  let recoveryDraft = $state({ enabled: false, sameIp: true, attempts: '' });
  let originalRecovery = $state<RecoveryPolicy>();
  let actionError = $state<{ profileId: string; error: ApiError } | null>(null);

  const runtimeOptions = $derived(
    (runtimes.config?.runtimes ?? []).map((r) => ({ value: r.id, label: runtimeLabel(r.id) }))
  );
  const routeTypes: RouteKind[] = ['single_hop', 'double_hop', 'provider_multi_hop'];
  const editorBinding = $derived(editing ? bindingOf(editing.id) : undefined);
  const shownPreferredRuntime = $derived(editorBinding?.runtime_id ?? preferredRuntime);
  const editorRuntimeOptions = $derived([
    { value: '', label: t('profiles.runtimeAutomatic') },
    ...runtimeOptions,
    ...(shownPreferredRuntime && !trusted(shownPreferredRuntime)
      ? [{ value: shownPreferredRuntime, label: runtimeLabel(shownPreferredRuntime) }]
      : [])
  ]);
  const editorRuntime = $derived(
    shownPreferredRuntime ? trusted(shownPreferredRuntime) : runtimeOptions[0]?.value
  );
  const editorRuntimeStatus = $derived(editorRuntime ? observation(editorRuntime) : undefined);
  const editorRouteLocked = $derived(
    Boolean(
      editing &&
      (editorBinding ||
        profileRoute(editing.id).reservation ||
        profileRecovering(editing.id) ||
        servedFor(editing.id))
    )
  );
  const editorImportLocked = $derived(
    Boolean(
      editing &&
      (editorBinding?.namespace ||
        profileRoute(editing.id).tunnel ||
        profileRoute(editing.id).reservation ||
        profileRecovering(editing.id) ||
        servedFor(editing.id))
    )
  );
  const editorImportAvailable = $derived(
    editorRuntimeStatus?.status === observedStatus.online &&
      (routeType === 'double_hop'
        ? editorRuntimeStatus.route_config_import === true
        : editorRuntimeStatus.config_import)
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

  // From the end of the profile's connect or disconnect until the routes are read again, the route
  // held is the one from before it.
  function routeSettling(profileId: string): boolean {
    const last = latestFor(profileId);
    const changesRoute =
      last?.kind === operationKind.connectProfile || last?.kind === operationKind.disconnectProfile;
    const ended = last?.completed_at;
    const observed = profiles.routes?.observed_at;
    return (
      changesRoute &&
      operationsState().settling &&
      ended !== undefined &&
      (!observed || Date.parse(observed) < Date.parse(ended))
    );
  }

  function openCreate(): void {
    openEditor();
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

  function openEditor(profile?: RoutingProfile, step: EditorStep = 'basics'): void {
    editorStep = step;
    name = profile?.name ?? '';
    routeType = routeKind(profile?.route);
    preferredRuntime = profile?.preferred_runtime_id ?? '';
    originalRecovery = profile ? policyFor(profile.id) : defaultRecoveryPolicy;
    const policy = originalRecovery ?? defaultRecoveryPolicy;
    recoveryDraft = {
      enabled: policy.enabled,
      sameIp: policy.same_ip,
      attempts: String(policy.max_attempts)
    };
    nameError = null;
    editing = profile ?? null;
    creating = !profile;
  }

  function closeNameDialog(): void {
    creating = false;
    editing = null;
  }

  // As the controller compares names: trimmed, case ignored.
  const nameTaken = $derived(
    profiles.profiles.some(
      (p) => p.id !== editing?.id && p.name.toLowerCase() === name.trim().toLowerCase()
    )
  );

  function draftRoute(): RouteDefinition {
    return {
      topology: routeType === 'double_hop' ? 'double_hop' : 'single_hop',
      transport: 'direct',
      provider_multi_hop: routeType === 'provider_multi_hop' ? true : undefined
    };
  }

  async function saveEditor(importFile = false, role?: RouteStageRole): Promise<void> {
    if (
      !formReady ||
      (importFile &&
        (!editorRuntime || !editorImportAvailable || editorImportLocked || mutationsLocked()))
    )
      return;

    const previous = editing;
    const runtimeId = editorRuntime;
    const profileName = name.trim();
    const route = routeType !== routeKind(previous?.route) ? draftRoute() : undefined;
    const runtime =
      preferredRuntime !== (previous?.preferred_runtime_id ?? '') ? preferredRuntime : undefined;
    if ((route || runtime !== undefined) && editorRouteLocked) return;

    saving = true;
    nameError = null;
    try {
      let saved = previous;
      if (!previous || profileName !== previous.name || route || runtime !== undefined) {
        saved =
          (previous
            ? await changeProfile(previous.id, profileName, route, runtime)
            : await addProfile(profileName, draftRoute(), runtime)) ??
          profiles.profiles.find((item) =>
            previous ? item.id === previous.id : item.name === profileName
          ) ??
          null;
      }
      if (!saved) {
        closeNameDialog();
        return;
      }
      // Saving the profile precedes the native picker and the separate recovery policy write.
      // Keep its ID for retries and for importing the second hop in the same editor.
      editing = saved;
      creating = false;
      if (originalRecovery && !recoveryLocked) {
        const policy: RecoveryPolicy = {
          enabled: recoveryDraft.enabled,
          same_ip: recoveryDraft.sameIp,
          max_attempts: attemptsValid ? attempts : originalRecovery.max_attempts
        };
        if (
          policy.enabled !== originalRecovery.enabled ||
          policy.same_ip !== originalRecovery.same_ip ||
          policy.max_attempts !== originalRecovery.max_attempts
        ) {
          await savePolicy(saved.id, policy);
          originalRecovery = policy;
        } else if (!previous) {
          void refreshPolicies();
        }
      }
      if (importFile && runtimeId) await importConfig(saved.id, runtimeId, role);
      else closeNameDialog();
    } catch (error) {
      nameError = toApiError(error);
    } finally {
      saving = false;
    }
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
    if (!runtimeId) return;
    void act(profile.id, () =>
      submit({ kind: operationKind.connectProfile, profile_id: profile.id, runtime_id: runtimeId })
    );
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
    void act(profile.id, () =>
      submit({ kind: operationKind.startProfileEndpoints, profile_id: profile.id })
    );
  }

  function stopEndpoints(profile: RoutingProfile): void {
    void act(profile.id, () =>
      submit({ kind: operationKind.stopProfileEndpoints, profile_id: profile.id })
    );
  }

  function recoveryText(profileId: string): string {
    const policy = policyFor(profileId);
    if (!policy) return policies.error ? t('profiles.recovery.unavailable') : t('common.empty');
    if (!policy.enabled) return t('profiles.recovery.off');
    return t(policy.same_ip ? 'profiles.recovery.onSameIp' : 'profiles.recovery.on', {
      count: policy.max_attempts
    });
  }

  const recoveryLocked = $derived(Boolean(editing && servedFor(editing.id)));
  const attempts = $derived(Number(recoveryDraft.attempts));
  const attemptsValid = $derived(
    Number.isInteger(attempts) &&
      attempts >= recoveryAttemptRange.min &&
      attempts <= recoveryAttemptRange.max
  );
  // A disabled policy keeps the attempts it had when the field reads none.
  const recoveryValid = $derived(attemptsValid || !recoveryDraft.enabled || recoveryLocked);
  const blockedRoutingChange = $derived(
    editorRouteLocked &&
      (routeType !== routeKind(editing?.route) ||
        preferredRuntime !== (editing?.preferred_runtime_id ?? ''))
  );
  const formReady = $derived(
    name.trim().length >= nameLengthRange.min &&
      !nameTaken &&
      recoveryValid &&
      !blockedRoutingChange &&
      !saving
  );
  const attemptsError = $derived(
    recoveryValid
      ? undefined
      : t('profiles.recovery.attemptsInvalid', {
          min: recoveryAttemptRange.min,
          max: recoveryAttemptRange.max
        })
  );

  function refresh(): void {
    void refreshProfiles();
    void refreshRuntimes();
    void refreshEndpoints();
    void refreshPolicies();
  }

  // An unread route shows no guarantee, green or not.
  function guarantees(route: ProfileRoute, state: RouteState) {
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
        value: t(`routes.state.${state}`),
        tone: routeTone[state],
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
      {@const state = routeSettling(profile.id) ? routeState.unknown : routeStateOf(profile.id)}
      {@const owned = endpointsFor(profile.id)}
      <Card
        tone={state === routeState.attention ? 'critical' : undefined}
        oncontextmenu={(event) => {
          event.preventDefault();
          context = { id: profile.id, point: { x: event.clientX, y: event.clientY } };
        }}
      >
        {#snippet header()}
          <span class="resource-icon"><Icon name="route" /></span>
          <button type="button" class="profile-title" onclick={() => openDetails(profile)}>
            <strong>{profile.name}</strong>
            <span class="text-code-small text-muted"
              >{route.tunnel?.namespace ?? shortId(profile.id)}</span
            >
          </button>
        {/snippet}
        {#snippet actions()}
          <Badge tone={routeTone[state]} busy={routeSettling(profile.id)}
            >{t(`routes.state.${state}`)}</Badge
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
            <MenuItem icon="sliders" onselect={() => openEditor(profile)}
              >{t('profiles.edit')}</MenuItem
            >
            {#if state === routeState.disconnected && routeSupported(profile.route)}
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
            <MenuItem icon="plus" onselect={() => void goto(endpointLink(profile.id))}
              >{t('endpoints.create')}</MenuItem
            >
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
          <Guarantees items={guarantees(route, state)} />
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
            <a class="action-link" href={endpointLink(profile.id)}>
              <Icon name="plus" size={14} />
              {t('profiles.addEndpoint')}
            </a>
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
      <Badge tone={routeTone[state]} busy={settling}>{t(`routes.state.${state}`)}</Badge>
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
          {#each guarantees(route, state) as item (item.label)}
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
      </section>
      <section class="detail-section">
        <div class="ep-head">
          <span class="text-overline">{t('profiles.endpoints')}</span>
          <a class="action-link" href={endpointLink(profile.id)}>
            <Icon name="plus" size={14} />
            {t('profiles.addEndpoint')}
          </a>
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
          { label: t('profiles.recovery'), value: recoveryText(profile.id) },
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
        <Button icon="sliders" onclick={() => openEditor(profile, 'routing')}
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
      {#if state === routeState.disconnected && routeSupported(profile.route)}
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
          disabled={mutationsLocked() || recovering}
          onclick={() => startEndpoints(profile)}>{t('profiles.startEndpoints')}</Button
        >
      {/if}
      <Button icon="sliders" onclick={() => openEditor(profile)}>{t('profiles.edit')}</Button>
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
  open={creating || editing !== null}
  title={editing ? t('profiles.editTitle') : t('profiles.createTitle')}
  stepLabel={t('endpoints.wizard.stepOf', {
    step: editorStep === 'basics' ? 1 : editorStep === 'routing' ? 2 : 3,
    total: 3
  })}
  stepTitle={t(`profiles.editor.${editorStep}`)}
  stepDescription={t(`profiles.editor.${editorStep}.hint`)}
  dismissible={!saving}
  onclose={closeNameDialog}
>
  {#snippet side()}
    <FormSteps
      overline={t('profiles.title')}
      label={editing ? t('profiles.editTitle') : t('profiles.createTitle')}
      note={t('endpoints.wizard.lockNote')}
      steps={editorSteps}
      current={editorStep}
      onchange={(step) => (editorStep = step)}
    />
  {/snippet}
  <form
    id="profile-editor"
    class="form"
    onsubmit={(event) => {
      event.preventDefault();
      void saveEditor();
    }}
  >
    {#if editorStep === 'basics'}
      <Field
        label={t('profiles.name')}
        for="profile-name"
        hint={t('profiles.nameHint')}
        error={nameTaken ? t('profiles.nameTaken') : undefined}
      >
        <TextInput
          id="profile-name"
          bind:value={name}
          invalid={nameTaken}
          disabled={saving}
          maxlength={nameLengthRange.max}
          autocomplete="off"
        />
      </Field>
    {:else if editorStep === 'routing'}
      <Fieldset legend={t('profiles.routeType')}>
        <div class="options">
          {#each routeTypes as kind (kind)}
            <OptionCard
              name="profile-topology"
              value={kind}
              title={t(`profiles.route.${kind}`)}
              description={t(`profiles.routeHint.${kind}`)}
              disabled={saving || editorRouteLocked}
              bind:group={routeType}
            />
          {/each}
          {#if editorRouteLocked}
            <p class="note text-secondary">{t('profiles.editRouteLocked')}</p>
          {/if}
        </div>
      </Fieldset>
      <Field label={t('profiles.runtime')} for="profile-runtime" hint={t('profiles.runtimeHint')}>
        <Select
          id="profile-runtime"
          options={editorRuntimeOptions}
          value={shownPreferredRuntime}
          disabled={saving || editorRouteLocked || !runtimes.config}
          aria-describedby="profile-runtime-message"
          onchange={(runtime) => (preferredRuntime = runtime)}
        />
      </Field>
      <Fieldset legend={t('profiles.wireguardConfigs')}>
        <div class="options">
          {#if editorImportLocked}
            <p class="note text-secondary">{t('profiles.editImportLocked')}</p>
          {:else if !editorRuntime}
            <p class="note text-secondary">{t('profiles.editImportNoRuntime')}</p>
          {:else if !editorImportAvailable}
            <p class="note text-secondary">
              {editorRuntimeStatus?.status === observedStatus.online
                ? t(
                    routeType === 'double_hop'
                      ? 'profiles.importHopNeedsUpdate'
                      : 'profiles.importNeedsUpdate'
                  )
                : t('profiles.editImportOffline')}
            </p>
          {:else}
            <p class="note text-secondary">{t('profiles.editImportSaves')}</p>
          {/if}
          {#each routeType === 'double_hop' ? routeStageRoles : [undefined] as role (role)}
            {@const operation =
              editing && editorRuntime
                ? latestImportFor(editing.id, editorRuntime, role)
                : undefined}
            <div class="route-actions">
              <Button
                type="button"
                icon="upload"
                disabled={!formReady ||
                  !editorImportAvailable ||
                  editorImportLocked ||
                  mutationsLocked()}
                onclick={() => void saveEditor(true, role)}
              >
                {t(role ? `profiles.importHop.${role}` : 'profiles.importConfig')}
              </Button>
              {#if operation}
                <Badge tone={operationTone(operation.status)}>
                  {t('profiles.lastImport', { status: t(`operations.status.${operation.status}`) })}
                </Badge>
                {#if operation.error_code}
                  <p class="note text-secondary">{codeText(operation.error_code)}</p>
                {/if}
              {/if}
            </div>
          {/each}
        </div>
      </Fieldset>
    {:else if originalRecovery}
      <SettingRow
        boxed
        title={t('profiles.killSwitch')}
        description={t('endpoints.wizard.killSwitchHint')}
        lockLabel={t('common.alwaysOn')}
      >
        {#snippet control()}
          <Switch checked locked label={t('profiles.killSwitch')} />
        {/snippet}
      </SettingRow>
      <SettingRow
        boxed
        title={t('profiles.uniqueIp')}
        description={t('profiles.requirement.egress')}
        lockLabel={t('common.enforced')}
      />
      {@render recoveryFields()}
    {:else}
      <p class="note text-secondary">{t('profiles.recovery.unavailable')}</p>
    {/if}
    {#if nameError}
      <ErrorBanner error={nameError} />
    {/if}
  </form>
  {#snippet footerStart()}
    {#if editorStep !== 'basics'}
      <Button
        variant="ghost"
        disabled={saving}
        onclick={() => (editorStep = editorStep === 'recovery' ? 'routing' : 'basics')}
      >
        {t('common.back')}
      </Button>
    {/if}
  {/snippet}
  {#snippet footer()}
    <Button disabled={saving} onclick={closeNameDialog}>{t('common.cancel')}</Button>
    {#if editorStep !== 'recovery'}
      <Button
        disabled={saving}
        icon="arrow-right"
        onclick={() => (editorStep = editorStep === 'basics' ? 'routing' : 'recovery')}
      >
        {t('common.continue')}
      </Button>
    {/if}
    <Button
      type="submit"
      form="profile-editor"
      variant="primary"
      busy={saving}
      disabled={!formReady}
    >
      {editing ? t('common.save') : t('profiles.create')}
    </Button>
  {/snippet}
</Modal>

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

{#snippet recoveryFields()}
  <SettingRow title={t('profiles.recovery.enabled')}>
    {#snippet control()}
      <Switch
        bind:checked={recoveryDraft.enabled}
        disabled={saving || recoveryLocked}
        label={t('profiles.recovery.enabled')}
      />
    {/snippet}
  </SettingRow>
  <SettingRow title={t('profiles.recovery.sameIp')} description={t('profiles.recovery.sameIpHint')}>
    {#snippet control()}
      <Switch
        bind:checked={recoveryDraft.sameIp}
        disabled={saving || recoveryLocked || !recoveryDraft.enabled}
        label={t('profiles.recovery.sameIp')}
      />
    {/snippet}
  </SettingRow>
  <Field
    label={t('profiles.recovery.attempts')}
    for="recovery-attempts"
    hint={t('profiles.recovery.attemptsHint', {
      min: recoveryAttemptRange.min,
      max: recoveryAttemptRange.max
    })}
    error={attemptsError}
  >
    <TextInput
      id="recovery-attempts"
      mono
      invalid={Boolean(attemptsError)}
      inputmode="numeric"
      disabled={saving || recoveryLocked || !recoveryDraft.enabled}
      bind:value={recoveryDraft.attempts}
    />
  </Field>
  {#if recoveryLocked}
    <p class="note text-secondary">{t('profiles.recovery.servedLocked')}</p>
  {/if}
{/snippet}

<style>
  .form {
    display: flex;
    flex-direction: column;
    gap: var(--space-md);
  }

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
    border-radius: var(--radius-control);
    color: var(--color-text-secondary);
    font-size: 12px;
    text-decoration: none;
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

  .note {
    margin: 0;
    font-size: 12px;
  }

  .route-actions {
    display: flex;
    flex-wrap: wrap;
    align-items: center;
    gap: var(--space-sm);
  }
</style>
