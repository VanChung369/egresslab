<script lang="ts">
  import { onMount } from 'svelte';
  import Button from '$lib/components/buttons/Button.svelte';
  import Card from '$lib/components/data/Card.svelte';
  import KeyValueList from '$lib/components/data/KeyValueList.svelte';
  import Banner from '$lib/components/feedback/Banner.svelte';
  import EmptyState from '$lib/components/feedback/EmptyState.svelte';
  import ErrorBanner from '$lib/components/feedback/ErrorBanner.svelte';
  import Loading from '$lib/components/feedback/Loading.svelte';
  import Checkbox from '$lib/components/inputs/Checkbox.svelte';
  import Field from '$lib/components/inputs/Field.svelte';
  import Fieldset from '$lib/components/inputs/Fieldset.svelte';
  import Select from '$lib/components/inputs/Select.svelte';
  import TextInput from '$lib/components/inputs/TextInput.svelte';
  import Modal from '$lib/components/overlays/Modal.svelte';
  import Guarantees from '$lib/components/patterns/Guarantees.svelte';
  import Badge from '$lib/components/status/Badge.svelte';
  import type { Tone } from '$lib/components/tone';
  import { toApiError, type ApiError } from '$lib/api/errors';
  import PageHeader from '$lib/features/PageHeader.svelte';
  import RoutesNotice from '$lib/features/RoutesNotice.svelte';
  import {
    codeText,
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
    servedFor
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
  import { routeState, topologyChanged } from '$lib/types/routes';
  import { observedStatus } from '$lib/types/runtime-status';

  const profiles = profilesState();
  const runtimes = runtimeState();
  const policies = policiesState();
  const endpoints = endpointsState();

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
  let importing = $state<{ profile: RoutingProfile; role?: RouteStageRole } | null>(null);
  let deleting = $state<RoutingProfile | null>(null);
  let recoveryDraft = $state({ enabled: false, sameIp: true, attempts: '' });
  let originalRecovery = $state<RecoveryPolicy>();
  let actionError = $state<{ profileId: string; error: ApiError } | null>(null);

  const runtimeOptions = $derived(
    (runtimes.config?.runtimes ?? []).map((r) => ({ value: r.id, label: runtimeLabel(r.id) }))
  );
  const routeTypes: RouteKind[] = ['single_hop', 'double_hop', 'provider_multi_hop'];
  const topologyOptions = $derived(
    routeTypes.map((value) => ({
      value,
      label: t(`profiles.route.${value}`)
    }))
  );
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

  // Only a helper seen online and without config staging rules the import out; unread is left to the controller.
  function importUnsupported(profileId: string): boolean {
    const id = runtimeFor(profileId);
    const seen = id === undefined ? undefined : observation(id);
    return seen?.status === observedStatus.online && !seen.config_import;
  }

  function canImportHop(profileId: string): boolean {
    const id = runtimeFor(profileId);
    const seen = id ? observation(id) : undefined;
    return seen?.status === observedStatus.online && seen.route_config_import === true;
  }

  function openCreate(): void {
    openEditor();
  }

  function openEditor(profile?: RoutingProfile): void {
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

  function confirmImport(): void {
    const request = importing;
    importing = null;
    // A refresh while the dialog was open may have changed the route.
    const profile = profiles.profiles.find((p) => p.id === request?.profile.id);
    if (!profile || !request) return;
    if (request.role) {
      if (routeKind(profile.route) !== 'double_hop' || !canImportHop(profile.id)) return;
    } else if (!routeSupported(profile.route) || importUnsupported(profile.id)) {
      return;
    }
    const runtimeId = runtimeFor(profile.id);
    if (!runtimeId) return;
    void act(profile.id, () => importConfig(profile.id, runtimeId, request.role));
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
  function guarantees(route: ProfileRoute, read: boolean) {
    const unknown = t('routes.state.unknown');
    const prepared = route.lease?.prepared === true;
    const healthy = route.lease?.monitor_healthy === true;
    return [
      {
        label: t('profiles.egress'),
        value: !read ? unknown : (route.reservation?.egress_ipv4 ?? t('profiles.egress.none')),
        tone: (read && route.reservation ? 'success' : 'neutral') as Tone,
        icon: 'globe' as const
      },
      {
        label: t('profiles.lease'),
        value: !read
          ? unknown
          : prepared
            ? t('profiles.lease.prepared')
            : t('profiles.lease.notPrepared'),
        tone: (read && prepared ? 'success' : 'neutral') as Tone,
        icon: 'lock' as const
      },
      {
        label: t('profiles.monitor'),
        value: !read
          ? unknown
          : !prepared
            ? t('common.empty')
            : healthy
              ? t('profiles.monitor.healthy')
              : t('profiles.monitor.unhealthy'),
        tone: (!read || !prepared ? 'neutral' : healthy ? 'success' : 'warning') as Tone,
        icon: 'activity' as const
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
      {@const binding = bindingOf(profile.id)}
      {@const runtime = binding?.runtime_id ?? runtimeFor(profile.id)}
      {@const settling = routeSettling(profile.id)}
      {@const shownRoute = settling ? routeState.unknown : routeStateOf(profile.id)}
      {@const last = latestFor(profile.id)}
      {@const stage = latestStageFor(profile.id)}
      {@const proxy = servedFor(profile.id)}
      {@const owned = endpointsFor(profile.id)}
      {@const served = owned.filter(isServed).length}
      {@const recovery = recoveryFor(profile.id)}
      {@const recovering = profileRecovering(profile.id)}
      {@const unsupported = !routeSupported(profile.route)}
      <Card title={profile.name}>
        {#snippet actions()}
          {#if settling}
            <Loading inline label={t('profiles.routeReading')} />
          {:else}
            <Badge tone={routeTone[shownRoute]}>{t(`routes.state.${shownRoute}`)}</Badge>
          {/if}
          <Button size="sm" variant="ghost" icon="sliders" onclick={() => openEditor(profile)}>
            {t('profiles.edit')}
          </Button>
          <Button
            size="sm"
            variant="ghost"
            icon="trash"
            label={t('profiles.delete')}
            disabled={mutationsLocked() || !deletable(profile.id)}
            title={binding || owned.length > 0 ? t('profiles.deleteBlocked') : undefined}
            onclick={() => (deleting = profile)}
          />
        {/snippet}

        <div class="profile">
          <p class="subtitle text-secondary">
            {t('profiles.wireguardOn', {
              runtime: runtime ? runtimeLabel(runtime) : t('profiles.unbound')
            })}
          </p>

          <Guarantees items={guarantees(route, shownRoute !== routeState.unknown)} />

          <KeyValueList
            items={[
              {
                label: t('profiles.route'),
                value: t(`profiles.route.${routeKind(profile.route)}`)
              },
              {
                label: t('profiles.stage'),
                value: stage ? shortId(stage) : t('profiles.stage.atConnect'),
                mono: Boolean(stage)
              },
              {
                label: t('profiles.namespace'),
                value: route.tunnel?.namespace ?? t('common.empty'),
                mono: true
              },
              {
                label: t('profiles.endpoints'),
                value: owned.length
                  ? t('profiles.endpointsCount', { served, total: owned.length })
                  : t('common.empty')
              },
              {
                label: t('profiles.recovery'),
                value: recoveryText(profile.id)
              },
              {
                label: t('profiles.lastOperation'),
                value: last
                  ? `${t(`operations.kind.${last.kind}`)} · ${t(`operations.status.${last.status}`)}`
                  : t('common.empty')
              }
            ]}
          />

          {#if route.tunnel?.error_code}
            <p class="note text-secondary">{codeText(route.tunnel.error_code)}</p>
          {/if}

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

          {#if unsupported}
            <p class="note text-secondary">{t('profiles.routeUnsupported')}</p>
          {/if}
          {#if shownRoute === routeState.attention && topologyChanged(route.tunnel, topologyOf(profile.route))}
            <p class="note text-secondary">{t('profiles.topologyChanged')}</p>
          {/if}

          <div class="route-actions">
            {#if shownRoute === routeState.disconnected}
              <Button
                variant="primary"
                icon="plug"
                disabled={mutationsLocked() ||
                  !runtimeFor(profile.id) ||
                  proxy !== undefined ||
                  unsupported}
                onclick={() => connect(profile)}
              >
                {t('profiles.connect')}
              </Button>
              {#if unsupported}
                {#each routeStageRoles as role}
                  <Button
                    variant="ghost"
                    icon="upload"
                    disabled={mutationsLocked() || proxy !== undefined || !canImportHop(profile.id)}
                    onclick={() => (importing = { profile, role })}
                  >
                    {t(`profiles.importHop.${role}`)}
                  </Button>
                {/each}
                {#if runtimeFor(profile.id) && !canImportHop(profile.id)}
                  <p class="note text-secondary">{t('profiles.importHopNeedsUpdate')}</p>
                {/if}
              {:else}
                <Button
                  variant="ghost"
                  icon="upload"
                  disabled={mutationsLocked() ||
                    !runtimeFor(profile.id) ||
                    proxy !== undefined ||
                    importUnsupported(profile.id)}
                  onclick={() => (importing = { profile })}
                >
                  {t('profiles.importConfig')}
                </Button>
                {#if importUnsupported(profile.id)}
                  <p class="note text-secondary">{t('profiles.importNeedsUpdate')}</p>
                {/if}
              {/if}
              {#if binding}
                <Button
                  variant="ghost"
                  icon="link"
                  disabled={mutationsLocked() || proxy !== undefined}
                  onclick={() => (unbinding = profile)}
                >
                  {t('profiles.unbind')}
                </Button>
                {#if !runtimeFor(profile.id)}
                  <p class="note text-secondary">{t('profiles.boundUntrusted')}</p>
                {/if}
              {/if}
            {:else if shownRoute === routeState.ready || shownRoute === routeState.attention}
              <Button
                variant="danger"
                icon="unplug"
                disabled={mutationsLocked() || proxy !== undefined}
                onclick={() => (disconnecting = profile)}
              >
                {t('profiles.disconnect')}
              </Button>
            {:else if !settling}
              <p class="note text-secondary">{t('profiles.stateUnknown')}</p>
            {/if}
            {#if shownRoute === routeState.ready && served < owned.length}
              <Button
                variant="ghost"
                icon="play"
                disabled={mutationsLocked() || recovering}
                onclick={() => startEndpoints(profile)}
              >
                {t('profiles.startEndpoints')}
              </Button>
            {/if}
            {#if served > 0}
              <Button
                variant="ghost"
                icon="stop"
                disabled={mutationsLocked()}
                onclick={() => stopEndpoints(profile)}
              >
                {t('profiles.stopEndpoints')}
              </Button>
            {/if}
            {#if proxy}
              <p class="note text-secondary">
                {t('profiles.endpointServed', { name: proxy.name })}
              </p>
            {/if}
          </div>
        </div>
      </Card>
    {/each}
  </div>
{/if}

<Modal
  open={creating || editing !== null}
  title={editing ? t('profiles.editTitle') : t('profiles.createTitle')}
  dismissible={!saving}
  onclose={closeNameDialog}
>
  <form
    id="profile-editor"
    class="form"
    onsubmit={(event) => {
      event.preventDefault();
      void saveEditor();
    }}
  >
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
    <Field
      label={t('profiles.routeType')}
      for="profile-topology"
      hint={editorRouteLocked
        ? t('profiles.editRouteLocked')
        : t(`profiles.routeHint.${routeType}`)}
    >
      <Select
        id="profile-topology"
        bind:value={routeType}
        options={topologyOptions}
        disabled={saving || editorRouteLocked}
        aria-describedby="profile-topology-message"
      />
    </Field>
    <Field label={t('profiles.runtime')} for="profile-runtime" hint={t('profiles.runtimeHint')}>
      <Select
        id="profile-runtime"
        options={editorRuntimeOptions}
        value={shownPreferredRuntime}
        disabled={saving || editorRouteLocked || !runtimes.config}
        aria-describedby="profile-runtime-message"
        onchange={(event) => (preferredRuntime = event.currentTarget.value)}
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
            editing && editorRuntime ? latestImportFor(editing.id, editorRuntime, role) : undefined}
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
    {#if originalRecovery}
      {@render recoveryFields()}
    {:else}
      <p class="note text-secondary">{t('profiles.recovery.unavailable')}</p>
    {/if}
    {#if nameError}
      <ErrorBanner error={nameError} />
    {/if}
  </form>
  {#snippet footer()}
    <Button disabled={saving} onclick={closeNameDialog}>{t('common.cancel')}</Button>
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
  open={importing !== null}
  tone="warning"
  icon="upload"
  title={t(importing?.role ? `profiles.importHop.${importing.role}` : 'profiles.importTitle', {
    name: importing?.profile.name ?? ''
  })}
  description={t(importing?.role ? 'profiles.importHopBody' : 'profiles.importBody', {
    name: importing?.profile.name ?? '',
    runtime: importing ? runtimeLabel(runtimeFor(importing.profile.id) ?? '') : ''
  })}
  onclose={() => (importing = null)}
>
  {#snippet footer()}
    <Button onclick={() => (importing = null)}>{t('common.cancel')}</Button>
    <Button variant="primary" icon="upload" disabled={mutationsLocked()} onclick={confirmImport}
      >{t('profiles.importChoose')}</Button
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
  <Fieldset legend={t('profiles.recovery')}>
    <div class="options">
      <Checkbox bind:checked={recoveryDraft.enabled} disabled={saving || recoveryLocked}>
        {t('profiles.recovery.enabled')}
      </Checkbox>
      <Checkbox
        bind:checked={recoveryDraft.sameIp}
        disabled={saving || recoveryLocked || !recoveryDraft.enabled}
        aria-describedby="recovery-same-ip-hint"
      >
        {t('profiles.recovery.sameIp')}
      </Checkbox>
      <p id="recovery-same-ip-hint" class="note text-secondary">
        {t('profiles.recovery.sameIpHint')}
      </p>
    </div>
  </Fieldset>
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
      invalid={Boolean(attemptsError)}
      type="number"
      inputmode="numeric"
      min={recoveryAttemptRange.min}
      max={recoveryAttemptRange.max}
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
    grid-template-columns: repeat(auto-fill, minmax(420px, 1fr));
    gap: var(--space-lg);
  }

  .profile {
    display: flex;
    flex-direction: column;
    gap: var(--space-md);
  }

  .subtitle {
    margin: 0;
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
