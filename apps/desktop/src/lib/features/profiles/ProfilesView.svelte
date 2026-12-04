<script lang="ts">
  import Button from '$lib/components/buttons/Button.svelte';
  import Card from '$lib/components/data/Card.svelte';
  import KeyValueList from '$lib/components/data/KeyValueList.svelte';
  import Banner from '$lib/components/feedback/Banner.svelte';
  import EmptyState from '$lib/components/feedback/EmptyState.svelte';
  import ErrorBanner from '$lib/components/feedback/ErrorBanner.svelte';
  import Skeleton from '$lib/components/feedback/Skeleton.svelte';
  import Field from '$lib/components/inputs/Field.svelte';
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
  import {
    activeOperation,
    importConfig,
    latestFor,
    latestStageFor,
    mutationsLocked,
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
  import { servedFor } from '$lib/state/proxy-endpoints.svelte';
  import { refreshRuntimes, runtimeLabel, runtimeState } from '$lib/state/runtime.svelte';
  import type { RoutingProfile } from '$lib/types/profile';

  const profiles = profilesState();
  const runtimes = runtimeState();

  let editing = $state<RoutingProfile | null>(null);
  let creating = $state(false);
  let name = $state('');
  let nameError = $state<ApiError | null>(null);
  let saving = $state(false);

  let disconnecting = $state<RoutingProfile | null>(null);
  let unbinding = $state<RoutingProfile | null>(null);
  let importing = $state<RoutingProfile | null>(null);
  let actionError = $state<{ profileId: string; error: ApiError } | null>(null);
  let chosenRuntime = $state<Record<string, string>>({});

  const runtimeOptions = $derived(
    (runtimes.config?.runtimes ?? []).map((r) => ({ value: r.id, label: runtimeLabel(r.id) }))
  );
  const running = $derived(activeOperation());

  function bindingOf(profileId: string) {
    return runtimes.config?.bindings.find((b) => b.profile_id === profileId);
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

  async function saveName(): Promise<void> {
    saving = true;
    nameError = null;
    try {
      if (editing) await changeProfileName(editing.id, name.trim());
      else await addProfile(name.trim());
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
      submit({ kind: 'connect_profile', profile_id: profile.id, runtime_id: runtimeId })
    );
  }

  function confirmDisconnect(): void {
    const profile = disconnecting;
    disconnecting = null;
    if (!profile) return;
    void act(profile.id, () => submit({ kind: 'disconnect_profile', profile_id: profile.id }));
  }

  function confirmUnbind(): void {
    const profile = unbinding;
    unbinding = null;
    if (!profile) return;
    void act(profile.id, () => submit({ kind: 'unbind_profile', profile_id: profile.id }));
  }

  function confirmImport(): void {
    const profile = importing;
    importing = null;
    if (!profile) return;
    const runtimeId = runtimeFor(profile.id);
    if (!runtimeId) return;
    void act(profile.id, () => importConfig(profile.id, runtimeId));
  }

  function refresh(): void {
    void refreshProfiles();
    void refreshRuntimes();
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
    <div class="loading" role="status" aria-label={t('profiles.loading')}>
      <Skeleton width="40%" />
      <Skeleton />
    </div>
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
      {@const routeState = routeStateOf(profile.id)}
      {@const last = latestFor(profile.id)}
      {@const stage = latestStageFor(profile.id)}
      {@const proxy = servedFor(profile.id)}
      <Card title={profile.name}>
        {#snippet actions()}
          <Badge tone={routeTone[routeState]}>{t(`routes.state.${routeState}`)}</Badge>
          <Button size="sm" variant="ghost" icon="sliders" onclick={() => openRename(profile)}>
            {t('profiles.rename')}
          </Button>
        {/snippet}

        <div class="profile">
          <p class="subtitle text-secondary">
            {t('profiles.wireguardOn', {
              runtime: binding ? runtimeLabel(binding.runtime_id) : t('profiles.unbound')
            })}
          </p>

          <Guarantees items={guarantees(route, routeState !== 'unknown')} />

          <KeyValueList
            items={[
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

          {#if last && (last.status === 'uncertain' || last.status === 'interrupted')}
            <Banner tone={operationTone(last.status)} title={t(`operations.status.${last.status}`)}>
              {t('profiles.lastUnfinished', { step: stepText(last.step) })}
            </Banner>
          {:else if last?.status === 'failed' && last.error_code}
            <Banner tone="critical" title={t('profiles.lastFailed', { step: stepText(last.step) })}>
              {codeText(last.error_code)}
            </Banner>
          {/if}

          {#if actionError?.profileId === profile.id}
            <ErrorBanner error={actionError.error} title={t('profiles.actionFailed')} />
          {/if}

          <div class="route-actions">
            {#if routeState === 'disconnected'}
              {#if !binding}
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
                disabled={mutationsLocked() || !runtimeFor(profile.id)}
                onclick={() => connect(profile)}
              >
                {t('profiles.connect')}
              </Button>
              <Button
                variant="ghost"
                icon="upload"
                disabled={mutationsLocked() || !runtimeFor(profile.id) || proxy !== undefined}
                onclick={() => (importing = profile)}
              >
                {t('profiles.importConfig')}
              </Button>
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
            {:else if routeState === 'ready' || routeState === 'attention'}
              <Button
                variant="danger"
                icon="unplug"
                disabled={mutationsLocked() || proxy !== undefined}
                onclick={() => (disconnecting = profile)}
              >
                {t('profiles.disconnect')}
              </Button>
            {:else}
              <p class="note text-secondary">{t('profiles.stateUnknown')}</p>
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
  title={editing ? t('profiles.renameTitle') : t('profiles.createTitle')}
  onclose={closeNameDialog}
>
  <form
    id="profile-name-form"
    onsubmit={(event) => {
      event.preventDefault();
      if (name.trim().length >= 2 && !saving) void saveName();
    }}
  >
    <Field label={t('profiles.name')} for="profile-name" hint={t('profiles.nameHint')}>
      <TextInput id="profile-name" bind:value={name} maxlength={64} autocomplete="off" />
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
      disabled={name.trim().length < 2 || saving}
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

<style>
  .loading {
    display: flex;
    flex-direction: column;
    gap: var(--space-md);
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
