<script lang="ts">
  import { onDestroy, untrack } from 'svelte';
  import Button from '$lib/components/buttons/Button.svelte';
  import Banner from '$lib/components/feedback/Banner.svelte';
  import ErrorBanner from '$lib/components/feedback/ErrorBanner.svelte';
  import Field from '$lib/components/inputs/Field.svelte';
  import Fieldset from '$lib/components/inputs/Fieldset.svelte';
  import OptionCard from '$lib/components/inputs/OptionCard.svelte';
  import Select from '$lib/components/inputs/Select.svelte';
  import Switch from '$lib/components/inputs/Switch.svelte';
  import TextInput from '$lib/components/inputs/TextInput.svelte';
  import FormSteps from '$lib/components/navigation/FormSteps.svelte';
  import Modal from '$lib/components/overlays/Modal.svelte';
  import SettingRow from '$lib/components/patterns/SettingRow.svelte';
  import Badge from '$lib/components/status/Badge.svelte';
  import { ApiError, toApiError } from '$lib/api/errors';
  import { codeText, operationTone } from '$lib/features/presentation';
  import { t } from '$lib/i18n/index.svelte';
  import {
    discardWireGuardConfig,
    prepareWireGuardConfig,
    type WireGuardPreview
  } from '$lib/api/transport/native';
  import type { ProfileEditorStep } from '$lib/state/modals.svelte';
  import {
    latestImportFor,
    mutationsLocked,
    profileRecovering,
    stagePreparedConfig,
    waitForOperation
  } from '$lib/state/operations.svelte';
  import {
    addProfile,
    changeProfile,
    profileRoute,
    profilesState
  } from '$lib/state/profiles.svelte';
  import { servedFor } from '$lib/state/proxy-endpoints.svelte';
  import {
    policiesState,
    policyFor,
    refreshPolicies,
    savePolicy
  } from '$lib/state/recovery-policies.svelte';
  import { observation, runtimeLabel, runtimeState } from '$lib/state/runtime.svelte';
  import {
    nameFits,
    nameLengthRange,
    nameTooLong,
    routeKind,
    routeStageRoles,
    routeTransport,
    transportChoices,
    transportOf,
    trimName,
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
  import { observedStatus } from '$lib/types/runtime-status';
  import { operationStatus } from '$lib/types/operations';

  type StageSlot = 'single' | RouteStageRole;
  const slotOf = (role?: RouteStageRole): StageSlot => role ?? 'single';

  let {
    open,
    profile,
    initialStep = 'basics',
    onclose
  }: {
    open: boolean;
    profile?: RoutingProfile;
    initialStep?: ProfileEditorStep;
    onclose: () => void;
  } = $props();

  const profiles = profilesState();
  const runtimes = runtimeState();
  const policies = policiesState();
  const routeTypes: RouteKind[] = ['single_hop', 'double_hop', 'provider_multi_hop'];

  let editing = $state<RoutingProfile | null>(null);
  let editorStep = $state<ProfileEditorStep>('basics');
  let name = $state('');
  let routeType = $state<RouteKind>('single_hop');
  let preferredRuntime = $state('');
  let recoveryDraft = $state({ enabled: false, sameIp: true, attempts: '' });
  let originalRecovery = $state<RecoveryPolicy>();
  let nameError = $state<ApiError | null>(null);
  let saving = $state(false);
  let pickingSlot = $state<StageSlot | null>(null);
  let pendingImports = $state<Partial<Record<StageSlot, WireGuardPreview>>>({});
  let stageAbort: AbortController | null = null;
  let initialized = false;

  function resetPending(): void {
    stageAbort?.abort();
    stageAbort = null;
    pickingSlot = null;
    if (Object.keys(pendingImports).length > 0) {
      pendingImports = {};
      void discardWireGuardConfig().catch(() => {});
    }
  }

  onDestroy(() => {
    resetPending();
  });

  $effect(() => {
    if (open) {
      if (!initialized) {
        initialized = true;
        untrack(() => {
          resetPending();
          editorStep = initialStep;
          name = profile?.name ?? '';
          routeType = routeKind(profile?.route);
          preferredRuntime = profile?.preferred_runtime_id ?? '';
          if (profile && !policies.loaded) void refreshPolicies();
          originalRecovery = profile ? policyFor(profile.id) : defaultRecoveryPolicy;
          const policy = originalRecovery ?? defaultRecoveryPolicy;
          recoveryDraft = {
            enabled: policy.enabled,
            sameIp: policy.same_ip,
            attempts: String(policy.max_attempts)
          };
          nameError = null;
          editing = profile ?? null;
        });
      }
    } else if (initialized) {
      initialized = false;
      untrack(() => {
        resetPending();
      });
    }
  });

  $effect(() => {
    if (!open || !profile || originalRecovery) return;
    const policy = policyFor(profile.id);
    if (!policy) return;
    originalRecovery = policy;
    recoveryDraft = {
      enabled: policy.enabled,
      sameIp: policy.same_ip,
      attempts: String(policy.max_attempts)
    };
  });

  $effect(() => {
    if (!open) return;
    if (routeType === 'double_hop') {
      untrack(() => {
        if (pendingImports.single) clearPending(undefined);
      });
    } else {
      untrack(() => {
        if (pendingImports.entry) clearPending('entry');
        if (pendingImports.exit) clearPending('exit');
      });
    }
  });

  const transportOptions = $derived(
    transportChoices.map((choice) => ({
      value: choice.id,
      label: t(`profiles.transport.${choice.id}`),
      disabled: !choice.available
    }))
  );
  const exitTransportOptions = $derived(
    transportOptions.filter((option) => option.value === routeTransport.direct)
  );

  const runtimeOptions = $derived(
    (runtimes.config?.runtimes ?? []).map((r) => ({ value: r.id, label: runtimeLabel(r.id) }))
  );

  function trusted(id: string | undefined): string | undefined {
    return runtimeOptions.some((option) => option.value === id) ? id : undefined;
  }

  function bindingOf(profileId: string) {
    return runtimes.config?.bindings.find((b) => b.profile_id === profileId);
  }

  const stepOrder: ProfileEditorStep[] = ['basics', 'routing', 'recovery'];
  const stepIndex = $derived(stepOrder.indexOf(editorStep));
  const nameTaken = $derived(
    profiles.profiles.some(
      (p) => p.id !== editing?.id && p.name.toLowerCase() === trimName(name).toLowerCase()
    )
  );
  const basicsValid = $derived(nameFits(name) && !nameTaken);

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

  const recoveryLocked = $derived(Boolean(editing && servedFor(editing.id)));
  const attempts = $derived(Number(recoveryDraft.attempts));
  const attemptsValid = $derived(
    Number.isInteger(attempts) &&
      attempts >= recoveryAttemptRange.min &&
      attempts <= recoveryAttemptRange.max
  );
  const recoveryValid = $derived(attemptsValid || !recoveryDraft.enabled || recoveryLocked);
  const blockedRoutingChange = $derived(
    editorRouteLocked &&
      (routeType !== routeKind(editing?.route) ||
        preferredRuntime !== (editing?.preferred_runtime_id ?? ''))
  );
  const activePendingRoles = $derived<(RouteStageRole | undefined)[]>(
    routeType === 'double_hop'
      ? routeStageRoles.filter((role) => Boolean(pendingImports[role]))
      : pendingImports.single
        ? [undefined]
        : []
  );
  const hasPendingImports = $derived(activePendingRoles.length > 0);
  const configsReady = $derived(
    routeType === 'double_hop'
      ? Boolean(pendingImports.entry && pendingImports.exit)
      : Boolean(pendingImports.single)
  );
  const routingValid = $derived(
    !blockedRoutingChange &&
      (editing
        ? !(hasPendingImports && (!editorRuntime || !editorImportAvailable || editorImportLocked))
        : Boolean(editorRuntime && editorImportAvailable && !editorImportLocked && configsReady))
  );
  const canAdvance = $derived(
    !saving &&
      pickingSlot === null &&
      (editorStep === 'basics' ? basicsValid : editorStep === 'routing' ? routingValid : false)
  );
  const editorSteps = $derived(
    stepOrder.map((value) => ({
      value,
      label: t(`profiles.editor.${value}`),
      description: t(`profiles.editor.${value}.hint`),
      done:
        !editing &&
        ((value === 'basics' && stepIndex > 0 && basicsValid) ||
          (value === 'routing' && stepIndex > 1 && routingValid)),
      disabled:
        saving ||
        pickingSlot !== null ||
        (!editing &&
          ((value === 'routing' && !basicsValid) ||
            (value === 'recovery' && (!basicsValid || !routingValid))))
    }))
  );
  const formReady = $derived(
    basicsValid &&
      routingValid &&
      recoveryValid &&
      !saving &&
      pickingSlot === null &&
      !(hasPendingImports && mutationsLocked())
  );
  const attemptsError = $derived(
    recoveryValid
      ? undefined
      : t('profiles.recovery.attemptsInvalid', {
          min: recoveryAttemptRange.min,
          max: recoveryAttemptRange.max
        })
  );

  function draftRoute(): RouteDefinition {
    return {
      topology: routeType === 'double_hop' ? 'double_hop' : 'single_hop',
      transport: routeTransport.direct,
      provider_multi_hop: routeType === 'provider_multi_hop' ? true : undefined
    };
  }

  function clearPending(role?: RouteStageRole): void {
    const slot = slotOf(role);
    if (!pendingImports[slot]) return;
    const next = { ...pendingImports };
    delete next[slot];
    pendingImports = next;
    void discardWireGuardConfig(role).catch(() => {});
  }

  async function pickConfig(role?: RouteStageRole): Promise<void> {
    if (
      !editorRuntime ||
      !editorImportAvailable ||
      editorImportLocked ||
      saving ||
      pickingSlot !== null
    )
      return;
    const slot = slotOf(role);
    pickingSlot = slot;
    nameError = null;
    try {
      const preview = await prepareWireGuardConfig('file', role);
      if (preview) {
        pendingImports = { ...pendingImports, [slot]: preview };
      }
    } catch (error) {
      nameError = toApiError(error);
    } finally {
      pickingSlot = null;
    }
  }

  async function saveEditor(): Promise<void> {
    if (!formReady) return;

    const previous = editing;
    const runtimeId = editorRuntime;
    const profileName = trimName(name);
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
        onclose();
        return;
      }
      editing = saved;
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
      const rolesToStage = [...activePendingRoles];
      if (rolesToStage.length > 0 && runtimeId) {
        stageAbort?.abort();
        const controller = new AbortController();
        stageAbort = controller;
        for (const role of rolesToStage) {
          try {
            const op = await stagePreparedConfig(saved.id, runtimeId, role);
            const done = op && (await waitForOperation(op, controller.signal));
            if (done?.status !== operationStatus.succeeded) {
              throw new ApiError(
                done?.error_code ?? 'CONFIG_IMPORT_UNCONFIRMED',
                t('profiles.importUnconfirmed'),
                0
              );
            }
            clearPending(role);
          } catch (error) {
            if (controller.signal.aborted) return;
            nameError = toApiError(error);
            editorStep = 'routing';
            return;
          }
        }
      }
      onclose();
    } catch (error) {
      if (!(error instanceof DOMException && error.name === 'AbortError')) {
        nameError = toApiError(error);
      }
    } finally {
      saving = false;
    }
  }
</script>

<Modal
  {open}
  title={editing ? t('profiles.editTitle') : t('profiles.createTitle')}
  stepLabel={t('endpoints.wizard.stepOf', {
    step: editorStep === 'basics' ? 1 : editorStep === 'routing' ? 2 : 3,
    total: 3
  })}
  stepTitle={t(`profiles.editor.${editorStep}`)}
  stepDescription={t(`profiles.editor.${editorStep}.hint`)}
  dismissible={!saving && pickingSlot === null}
  {onclose}
>
  {#snippet side()}
    <FormSteps
      overline={t('profiles.title')}
      label={editing ? t('profiles.editTitle') : t('profiles.createTitle')}
      note={t('endpoints.wizard.lockNote')}
      steps={editorSteps}
      current={editorStep}
      onchange={(step) => {
        if (!editorSteps.find((item) => item.value === step)?.disabled) {
          editorStep = step;
        }
      }}
    />
  {/snippet}
  <form
    id="profile-editor"
    class="form"
    onsubmit={(event) => {
      event.preventDefault();
      if (!editing && editorStep !== 'recovery') {
        if (canAdvance) {
          editorStep = editorStep === 'basics' ? 'routing' : 'recovery';
        }
        return;
      }
      void saveEditor();
    }}
  >
    {#if editorStep === 'basics'}
      <Field
        label={t('profiles.name')}
        for="profile-name"
        hint={t('profiles.nameHint')}
        error={nameTaken
          ? t('profiles.nameTaken')
          : nameTooLong(name)
            ? t('profiles.nameTooLong', { max: nameLengthRange.max })
            : undefined}
      >
        <TextInput
          id="profile-name"
          bind:value={name}
          invalid={nameTaken || nameTooLong(name)}
          disabled={saving}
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
      {#snippet entryTransport(note: string)}
        <Select
          id="profile-transport-entry"
          value={transportOf(editing?.route)}
          options={transportOptions}
          disabled={saving || editorRouteLocked}
          aria-describedby={note}
        />
      {/snippet}
      {#if routeType === 'double_hop'}
        <Fieldset legend={t('profiles.transport')}>
          <div class="options">
            <Field label={t('profiles.hop.entry')} for="profile-transport-entry">
              {@render entryTransport('profile-transport-note')}
            </Field>
            <Field label={t('profiles.hop.exit')} for="profile-transport-exit">
              <Select
                id="profile-transport-exit"
                value={routeTransport.direct}
                options={exitTransportOptions}
                disabled
                aria-describedby="profile-transport-note"
              />
            </Field>
            <p class="note text-secondary" id="profile-transport-note">
              {t('profiles.transport.unavailable')}
            </p>
          </div>
        </Fieldset>
      {:else}
        <Field
          label={t('profiles.transport')}
          for="profile-transport-entry"
          hint={t('profiles.transport.unavailable')}
        >
          {@render entryTransport('profile-transport-entry-message')}
        </Field>
      {/if}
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
          <div
            class:hop-grid={routeType === 'double_hop'}
            class:hop-single={routeType !== 'double_hop'}
          >
            {#each routeType === 'double_hop' ? routeStageRoles : [undefined] as role (role)}
              {@const slot = slotOf(role)}
              {@const pending = pendingImports[slot]}
              {@const operation =
                editing && editorRuntime
                  ? latestImportFor(editing.id, editorRuntime, role)
                  : undefined}
              <div class="hop-item">
                <Button
                  type="button"
                  icon="upload"
                  busy={pickingSlot === slot}
                  disabled={saving ||
                    pickingSlot !== null ||
                    !editorImportAvailable ||
                    editorImportLocked ||
                    mutationsLocked()}
                  onclick={() => void pickConfig(role)}
                >
                  {t(role ? `profiles.importHop.${role}` : 'profiles.importConfig')}
                </Button>
                {#if pending}
                  <div class="hop-status">
                    <Badge tone="info">{t('profiles.importSelected')}</Badge>
                    {#if pending.endpoint}
                      <span class="pending-endpoint text-code">{pending.endpoint}</span>
                    {/if}
                    <Button
                      variant="ghost"
                      size="xs"
                      icon="close"
                      label={t('profiles.importClear')}
                      disabled={saving}
                      onclick={() => clearPending(role)}
                    />
                  </div>
                {:else if operation}
                  <div class="hop-status">
                    <Badge tone={operationTone(operation.status)}>
                      {t('profiles.lastImport', {
                        status: t(`operations.status.${operation.status}`)
                      })}
                    </Badge>
                    {#if operation.error_code}
                      <p class="note text-secondary">{codeText(operation.error_code)}</p>
                    {/if}
                  </div>
                {/if}
              </div>
            {/each}
          </div>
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
      {#if routeType === 'double_hop' && recoveryDraft.enabled}
        <Banner tone="info" title={t('profiles.recovery.doubleHopTitle')}>
          {t('profiles.recovery.doubleHopBody')}
        </Banner>
      {/if}
      <SettingRow title={t('profiles.recovery.enabled')}>
        {#snippet control()}
          <Switch
            bind:checked={recoveryDraft.enabled}
            disabled={saving || recoveryLocked}
            label={t('profiles.recovery.enabled')}
          />
        {/snippet}
      </SettingRow>
      <SettingRow
        title={t(
          routeType === 'double_hop' ? 'profiles.recovery.sameExitIp' : 'profiles.recovery.sameIp'
        )}
        description={t(
          routeType === 'double_hop'
            ? 'profiles.recovery.sameExitIpHint'
            : 'profiles.recovery.sameIpHint'
        )}
      >
        {#snippet control()}
          <Switch
            bind:checked={recoveryDraft.sameIp}
            disabled={saving || recoveryLocked || !recoveryDraft.enabled}
            label={t(
              routeType === 'double_hop'
                ? 'profiles.recovery.sameExitIp'
                : 'profiles.recovery.sameIp'
            )}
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
        disabled={saving || pickingSlot !== null}
        onclick={() => (editorStep = editorStep === 'recovery' ? 'routing' : 'basics')}
      >
        {t('common.back')}
      </Button>
    {/if}
  {/snippet}
  {#snippet footer()}
    <Button disabled={saving || pickingSlot !== null} onclick={onclose}>{t('common.cancel')}</Button
    >
    {#if editorStep !== 'recovery'}
      <Button
        variant={editing ? 'secondary' : 'primary'}
        disabled={!canAdvance}
        trailingIcon="arrow-right"
        onclick={() => (editorStep = editorStep === 'basics' ? 'routing' : 'recovery')}
      >
        {t('common.continue')}
      </Button>
    {/if}
    {#if editing || editorStep === 'recovery'}
      <Button
        type="submit"
        form="profile-editor"
        variant="primary"
        busy={saving}
        disabled={!formReady}
      >
        {editing ? t('common.save') : t('profiles.create')}
      </Button>
    {/if}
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

  .note {
    margin: 0;
    font-size: 12px;
  }

  .hop-grid {
    display: grid;
    grid-template-columns: repeat(2, minmax(0, 1fr));
    gap: var(--space-sm);
  }

  .hop-single {
    display: flex;
    flex-wrap: wrap;
    gap: var(--space-sm);
  }

  .hop-item {
    display: flex;
    flex-direction: column;
    gap: 6px;
    min-width: 0;
  }

  .hop-grid .hop-item > :global(.button) {
    width: 100%;
  }

  .hop-status {
    display: flex;
    flex-wrap: wrap;
    align-items: center;
    gap: 6px;
  }

  .pending-endpoint {
    min-width: 0;
    overflow: hidden;
    text-overflow: ellipsis;
    white-space: nowrap;
    font-size: 12px;
    color: var(--color-text-secondary);
  }

  @media (max-width: 560px) {
    .hop-grid {
      grid-template-columns: 1fr;
    }
  }
</style>
