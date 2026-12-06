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
    latestStageFor,
    mutationsLocked,
    operationsState,
    profileRecovering,
    recoveryFor,
    submit
  } from '$lib/state/operations.svelte';
  import {
    addProfile,
    changeProfileName,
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
    routeSupported,
    topologyOf,
    type RoutingProfile
  } from '$lib/types/profile';
  import { defaultRecoveryPolicy, recoveryAttemptRange } from '$lib/types/recovery-policies';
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
  let nameError = $state<ApiError | null>(null);
  let saving = $state(false);

  let disconnecting = $state<RoutingProfile | null>(null);
  let unbinding = $state<RoutingProfile | null>(null);
  let importing = $state<RoutingProfile | null>(null);
  let deleting = $state<RoutingProfile | null>(null);
  let recoveryEditing = $state<RoutingProfile | null>(null);
  let recoveryDraft = $state({ enabled: false, sameIp: true, attempts: '' });
  let recoveryError = $state<ApiError | null>(null);
  let recoverySaving = $state(false);
  let actionError = $state<{ profileId: string; error: ApiError } | null>(null);
  let chosenRuntime = $state<Record<string, string>>({});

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
    return trusted(chosenRuntime[profileId]) ?? runtimeOptions[0]?.value;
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

  function openCreate(): void {
    name = '';
    nameError = null;
    creating = true;
  }

  function openRename(profile: RoutingProfile): void {
    name = profile.name;
    nameError = null;
    editing = profile;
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

  async function saveName(): Promise<void> {
    saving = true;
    nameError = null;
    try {
      if (editing) await changeProfileName(editing.id, name.trim());
      else {
        await addProfile(name.trim());
        void refreshPolicies();
      }
      closeNameDialog();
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
    const id = importing?.id;
    importing = null;
    // A refresh while the dialog was open may have changed the route.
    const profile = profiles.profiles.find((p) => p.id === id);
    if (!profile || !routeSupported(profile.route)) return;
    const runtimeId = runtimeFor(profile.id);
    if (!runtimeId) return;
    void act(profile.id, () => importConfig(profile.id, runtimeId));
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

  // Only a policy read from the controller is edited: a default shown after a failed read would be
  // saved over the stored one.
  function openRecovery(profile: RoutingProfile): void {
    const policy = policyFor(profile.id);
    if (!policy) return;
    recoveryDraft = {
      enabled: policy.enabled,
      sameIp: policy.same_ip,
      attempts: String(policy.max_attempts)
    };
    recoveryError = null;
    recoveryEditing = profile;
  }

  const recoveryLocked = $derived(
    recoveryEditing ? servedFor(recoveryEditing.id) !== undefined : false
  );
  const attempts = $derived(Number(recoveryDraft.attempts));
  const attemptsValid = $derived(
    Number.isInteger(attempts) &&
      attempts >= recoveryAttemptRange.min &&
      attempts <= recoveryAttemptRange.max
  );
  // A disabled policy keeps the attempts it had when the field reads none.
  const recoveryValid = $derived(attemptsValid || !recoveryDraft.enabled);
  const attemptsError = $derived(
    recoveryValid
      ? undefined
      : t('profiles.recovery.attemptsInvalid', {
          min: recoveryAttemptRange.min,
          max: recoveryAttemptRange.max
        })
  );

  async function saveRecovery(): Promise<void> {
    const profile = recoveryEditing;
    if (!profile) return;
    recoverySaving = true;
    recoveryError = null;
    try {
      await savePolicy(profile.id, {
        enabled: recoveryDraft.enabled,
        same_ip: recoveryDraft.sameIp,
        max_attempts: attemptsValid
          ? attempts
          : (policyFor(profile.id) ?? defaultRecoveryPolicy).max_attempts
      });
      recoveryEditing = null;
    } catch (error) {
      recoveryError = toApiError(error);
    } finally {
      recoverySaving = false;
    }
  }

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
          <Button size="sm" variant="ghost" icon="sliders" onclick={() => openRename(profile)}>
            {t('profiles.rename')}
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
              runtime: binding ? runtimeLabel(binding.runtime_id) : t('profiles.unbound')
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
              {#if !binding && !unsupported}
                <div class="runtime-select">
                  <Select
                    compact
                    aria-label={t('profiles.runtime')}
                    value={runtimeFor(profile.id)}
                    options={runtimeOptions}
                    disabled={runtimeOptions.length === 0}
                    onchange={(event) =>
                      (chosenRuntime[profile.id] = (
                        event.currentTarget as HTMLSelectElement
                      ).value)}
                  />
                </div>
              {/if}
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
              <Button
                variant="ghost"
                icon="upload"
                disabled={mutationsLocked() ||
                  !runtimeFor(profile.id) ||
                  proxy !== undefined ||
                  importUnsupported(profile.id) ||
                  unsupported}
                onclick={() => (importing = profile)}
              >
                {t('profiles.importConfig')}
              </Button>
              {#if importUnsupported(profile.id) && !unsupported}
                <p class="note text-secondary">{t('profiles.importNeedsUpdate')}</p>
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
            <Button
              variant="ghost"
              icon="shield-check"
              disabled={policyFor(profile.id) === undefined}
              title={policies.error ? t('profiles.recovery.unavailable') : undefined}
              onclick={() => openRecovery(profile)}
            >
              {t('profiles.recovery.edit')}
            </Button>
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
  title={editing ? t('profiles.renameTitle') : t('profiles.createTitle')}
  onclose={closeNameDialog}
>
  <form
    id="profile-name-form"
    onsubmit={(event) => {
      event.preventDefault();
      if (name.trim().length >= nameLengthRange.min && !nameTaken && !saving) void saveName();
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
        maxlength={nameLengthRange.max}
        autocomplete="off"
      />
    </Field>
    {#if nameError}
      <ErrorBanner error={nameError} />
    {/if}
  </form>
  {#snippet footer()}
    <Button onclick={closeNameDialog}>{t('common.cancel')}</Button>
    <Button
      type="submit"
      form="profile-name-form"
      variant="primary"
      busy={saving}
      disabled={name.trim().length < nameLengthRange.min || nameTaken || saving}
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
  title={t('profiles.importTitle', { name: importing?.name ?? '' })}
  description={t('profiles.importBody', {
    runtime: importing ? runtimeLabel(runtimeFor(importing.id) ?? '') : ''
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

<Modal
  open={recoveryEditing !== null}
  icon="shield-check"
  title={t('profiles.recovery.title', { name: recoveryEditing?.name ?? '' })}
  description={t('profiles.recovery.body')}
  onclose={() => (recoveryEditing = null)}
>
  <form
    id="recovery-form"
    class="form"
    onsubmit={(event) => {
      event.preventDefault();
      if (recoveryValid && !recoverySaving && !recoveryLocked) void saveRecovery();
    }}
  >
    <Fieldset legend={t('profiles.recovery')} hideLegend>
      <div class="options">
        <Checkbox bind:checked={recoveryDraft.enabled} disabled={recoveryLocked}>
          {t('profiles.recovery.enabled')}
        </Checkbox>
        <Checkbox
          bind:checked={recoveryDraft.sameIp}
          disabled={recoveryLocked || !recoveryDraft.enabled}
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
        disabled={recoveryLocked || !recoveryDraft.enabled}
        bind:value={recoveryDraft.attempts}
      />
    </Field>
    {#if recoveryLocked}
      <p class="note text-secondary">{t('profiles.recovery.servedLocked')}</p>
    {/if}
    {#if recoveryError}
      <ErrorBanner error={recoveryError} />
    {/if}
  </form>
  {#snippet footer()}
    <Button onclick={() => (recoveryEditing = null)}>{t('common.cancel')}</Button>
    <Button
      type="submit"
      form="recovery-form"
      variant="primary"
      busy={recoverySaving}
      disabled={!recoveryValid || recoverySaving || recoveryLocked}
    >
      {t('common.save')}
    </Button>
  {/snippet}
</Modal>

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

  .runtime-select {
    min-width: 200px;
  }
</style>
