<script lang="ts">
  import { untrack } from 'svelte';
  import Button from '$lib/components/buttons/Button.svelte';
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
  import { toApiError, type ApiError } from '$lib/api/errors';
  import { codeText, operationTone } from '$lib/features/presentation';
  import { t } from '$lib/i18n/index.svelte';
  import type { ProfileEditorStep } from '$lib/state/modals.svelte';
  import { importConfig, latestImportFor, mutationsLocked } from '$lib/state/operations.svelte';
  import {
    addProfile,
    changeProfile,
    profileRoute,
    profilesState
  } from '$lib/state/profiles.svelte';
  import { profileRecovering } from '$lib/state/operations.svelte';
  import { servedFor } from '$lib/state/proxy-endpoints.svelte';
  import {
    policiesState,
    policyFor,
    refreshPolicies,
    savePolicy
  } from '$lib/state/recovery-policies.svelte';
  import { observation, runtimeLabel, runtimeState } from '$lib/state/runtime.svelte';
  import {
    nameLengthRange,
    routeKind,
    routeStageRoles,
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
  let initialized = false;

  $effect(() => {
    if (open) {
      if (!initialized) {
        initialized = true;
        untrack(() => {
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
    } else {
      initialized = false;
    }
  });

  const runtimeOptions = $derived(
    (runtimes.config?.runtimes ?? []).map((r) => ({ value: r.id, label: runtimeLabel(r.id) }))
  );

  function trusted(id: string | undefined): string | undefined {
    return runtimeOptions.some((option) => option.value === id) ? id : undefined;
  }

  function bindingOf(profileId: string) {
    return runtimes.config?.bindings.find((b) => b.profile_id === profileId);
  }

  const editorSteps = $derived(
    (['basics', 'routing', 'recovery'] as const).map((value) => ({
      value,
      label: t(`profiles.editor.${value}`),
      description: t(`profiles.editor.${value}.hint`),
      disabled: saving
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

  const nameTaken = $derived(
    profiles.profiles.some(
      (p) => p.id !== editing?.id && p.name.toLowerCase() === name.trim().toLowerCase()
    )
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
      if (importFile && runtimeId) await importConfig(saved.id, runtimeId, role);
      else onclose();
    } catch (error) {
      nameError = toApiError(error);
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
  dismissible={!saving}
  {onclose}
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
          <div
            class:hop-grid={routeType === 'double_hop'}
            class:hop-single={routeType !== 'double_hop'}
          >
            {#each routeType === 'double_hop' ? routeStageRoles : [undefined] as role (role)}
              {@const operation =
                editing && editorRuntime
                  ? latestImportFor(editing.id, editorRuntime, role)
                  : undefined}
              <div class="hop-item">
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
        title={t('profiles.recovery.sameIp')}
        description={t('profiles.recovery.sameIpHint')}
      >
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
    <Button disabled={saving} onclick={onclose}>{t('common.cancel')}</Button>
    {#if editorStep !== 'recovery'}
      <Button
        disabled={saving}
        trailingIcon="arrow-right"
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

  .hop-grid .hop-item :global(.button) {
    width: 100%;
  }

  .hop-status {
    display: flex;
    flex-wrap: wrap;
    align-items: center;
    gap: 6px;
  }

  @media (max-width: 560px) {
    .hop-grid {
      grid-template-columns: 1fr;
    }
  }
</style>
