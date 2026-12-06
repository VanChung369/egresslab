<script lang="ts">
  import Button from '$lib/components/buttons/Button.svelte';
  import Card from '$lib/components/data/Card.svelte';
  import Table from '$lib/components/data/Table.svelte';
  import Banner from '$lib/components/feedback/Banner.svelte';
  import EmptyState from '$lib/components/feedback/EmptyState.svelte';
  import ErrorBanner from '$lib/components/feedback/ErrorBanner.svelte';
  import Loading from '$lib/components/feedback/Loading.svelte';
  import Field from '$lib/components/inputs/Field.svelte';
  import SegmentedControl from '$lib/components/inputs/SegmentedControl.svelte';
  import Select from '$lib/components/inputs/Select.svelte';
  import TextInput from '$lib/components/inputs/TextInput.svelte';
  import Modal from '$lib/components/overlays/Modal.svelte';
  import Badge from '$lib/components/status/Badge.svelte';
  import CopyButton from '$lib/components/status/CopyButton.svelte';
  import { controllerErrorCodes, toApiError, type ApiError } from '$lib/api/errors';
  import { apiConfig } from '$lib/api/config';
  import { getEndpointCredentials } from '$lib/api/services/proxy-endpoints';
  import PageHeader from '$lib/features/PageHeader.svelte';
  import { bytesText, codeText, endpointTone, shortId, stepText } from '$lib/features/presentation';
  import { formatDateTime, locale, t } from '$lib/i18n/index.svelte';
  import {
    activeOperation,
    checkedAddress,
    latestForEndpoint,
    mutationsLocked,
    profileRecovering,
    submit
  } from '$lib/state/operations.svelte';
  import { profileName, profilesState, routeStateOf } from '$lib/state/profiles.svelte';
  import {
    addProxyEndpoint,
    endpointsState,
    isServed,
    refreshEndpoints,
    removeProxyEndpoint,
    shownState
  } from '$lib/state/proxy-endpoints.svelte';
  import { isUnfinished, operationKind, operationStatus } from '$lib/types/operations';
  import {
    endpointState,
    isProxyProtocol,
    proxyPortRange,
    proxyProtocol,
    proxyProtocols,
    proxyUrlSchemes,
    type EndpointCredentials,
    type EndpointStatus,
    type ProxyProtocol
  } from '$lib/types/proxy-endpoints';
  import { nameLengthRange, routeSupported } from '$lib/types/profile';
  import { routeState } from '$lib/types/routes';

  const endpoints = endpointsState();
  const profiles = profilesState();

  const running = $derived(activeOperation());
  const items = $derived(endpoints.view?.items ?? []);
  const profileOptions = $derived(profiles.profiles.map((p) => ({ value: p.id, label: p.name })));
  const protocolOptions = proxyProtocols.map((value) => ({
    value,
    label: t(`endpoints.protocol.${value}`)
  }));

  let creating = $state(false);
  let draft = $state({
    name: '',
    profileId: '',
    protocol: proxyProtocol.socks5 as ProxyProtocol,
    port: ''
  });
  let createError = $state<ApiError | null>(null);
  let saving = $state(false);

  let deleting = $state<EndpointStatus | null>(null);
  let actionError = $state<{ endpointId: string; error: ApiError } | null>(null);

  let revealing = $state<EndpointStatus | null>(null);
  let credentials = $state<EndpointCredentials | null>(null);
  let credentialsError = $state<ApiError | null>(null);
  let passwordShown = $state(false);
  let rotating = $state<EndpointStatus | null>(null);

  const port = $derived(Number(draft.port));
  const draftProfile = $derived(
    profiles.profiles.find((profile) => profile.id === draft.profileId)
  );
  // As the controller compares them: names trimmed, case ignored.
  const nameTaken = $derived(
    items.some((e) => e.name.toLowerCase() === draft.name.trim().toLowerCase())
  );
  const portTaken = $derived(draft.port !== '' && items.some((e) => e.port === port));
  const draftValid = $derived(
    draft.name.trim().length >= nameLengthRange.min &&
      !nameTaken &&
      !portTaken &&
      draft.profileId !== '' &&
      Number.isInteger(port) &&
      port >= proxyPortRange.min &&
      port <= proxyPortRange.max
  );

  function openCreate(): void {
    const supported = profiles.profiles.filter((profile) => routeSupported(profile.route));
    const preferred =
      supported.find((profile) => routeStateOf(profile.id) === routeState.ready) ?? supported[0];
    draft = {
      name: '',
      profileId: preferred?.id ?? profileOptions[0]?.value ?? '',
      protocol: proxyProtocol.socks5,
      port: ''
    };
    createError = null;
    creating = true;
  }

  async function create(): Promise<void> {
    saving = true;
    createError = null;
    try {
      await addProxyEndpoint({
        name: draft.name.trim(),
        protocol: draft.protocol,
        profile_id: draft.profileId,
        port
      });
      creating = false;
    } catch (error) {
      createError = toApiError(error);
    } finally {
      saving = false;
    }
  }

  async function act(endpointId: string, run: () => Promise<unknown>): Promise<void> {
    actionError = null;
    try {
      await run();
    } catch (error) {
      actionError = { endpointId, error: toApiError(error) };
    }
  }

  function start(item: EndpointStatus): void {
    void act(item.endpoint_id, () =>
      submit({ kind: operationKind.startEndpoint, endpoint_id: item.endpoint_id })
    );
  }

  function stop(item: EndpointStatus): void {
    void act(item.endpoint_id, () =>
      submit({ kind: operationKind.stopEndpoint, endpoint_id: item.endpoint_id })
    );
  }

  function check(item: EndpointStatus): void {
    void act(item.endpoint_id, () =>
      submit({
        kind: operationKind.checkConnection,
        endpoint_id: item.endpoint_id,
        check_url: apiConfig.connectionCheckUrl
      })
    );
  }

  function confirmRotate(): void {
    const item = rotating;
    rotating = null;
    if (!item) return;
    closeCredentials();
    void act(item.endpoint_id, () =>
      submit({ kind: operationKind.rotateCredentials, endpoint_id: item.endpoint_id })
    );
  }

  function confirmDelete(): void {
    const item = deleting;
    deleting = null;
    if (!item) return;
    void act(item.endpoint_id, () => removeProxyEndpoint(item.endpoint_id));
  }

  async function reveal(item: EndpointStatus): Promise<void> {
    revealing = item;
    credentials = null;
    credentialsError = null;
    passwordShown = false;
    try {
      const read = await getEndpointCredentials(item.endpoint_id);
      if (revealing === item) credentials = read;
    } catch (error) {
      if (revealing === item) credentialsError = toApiError(error);
    }
  }

  // The dialog's endpoint as the last poll read it: it may start or stop while the dialog is open.
  const revealedServed = $derived.by(() => {
    if (!revealing) return false;
    const id = revealing.endpoint_id;
    return isServed(items.find((item) => item.endpoint_id === id) ?? revealing);
  });

  function closeCredentials(): void {
    revealing = null;
    credentials = null;
    credentialsError = null;
    passwordShown = false;
  }

  // An operation queued or running on the endpoint, a start of its whole profile's included.
  const operatedOn = (item: EndpointStatus) =>
    running?.endpoint_id === item.endpoint_id ||
    (running?.kind === operationKind.startProfileEndpoints &&
      running.profile_id === item.profile_id);

  // Credentials read during a rotation would be the old ones, out of force once it commits.
  const rotatingNow = (item: EndpointStatus) =>
    running?.kind === operationKind.rotateCredentials && running.endpoint_id === item.endpoint_id;

  const listen = (item: EndpointStatus) => `${item.listen_host}:${item.port}`;

  const protocolText = (protocol: string) =>
    isProxyProtocol(protocol) ? t(`endpoints.protocol.${protocol}`) : protocol || t('common.empty');

  const proxyUrl = (protocol: ProxyProtocol, item: EndpointStatus, user: string, secret: string) =>
    `${proxyUrlSchemes[protocol]}://${encodeURIComponent(user)}:${secret}@${listen(item)}`;
</script>

<PageHeader title={t('endpoints.title')} description={t('endpoints.description')}>
  {#snippet actions()}
    <Button icon="refresh" onclick={() => void refreshEndpoints()}>{t('common.refresh')}</Button>
    <Button
      icon="plus"
      variant="primary"
      disabled={profileOptions.length === 0}
      onclick={openCreate}
    >
      {t('endpoints.create')}
    </Button>
  {/snippet}
</PageHeader>

{#if running}
  <Banner tone="info" icon="loader" title={t(`operations.kind.${running.kind}`)}>
    {t('profiles.operationRunning', { step: stepText(running.step) })}
  </Banner>
{/if}

{#if endpoints.error}
  <ErrorBanner error={endpoints.error} title={t('endpoints.loadFailed')} />
{:else if endpoints.view?.error_code}
  <Banner tone="warning" icon="alert-triangle" title={t('endpoints.unread')}>
    {codeText(endpoints.view.error_code)}
  </Banner>
{/if}

<Card
  title={t('endpoints.title')}
  count={endpoints.view && !endpoints.view.error_code ? items.length : undefined}
  flush
>
  {#if !endpoints.loaded}
    <div class="loading"><Loading label={t('endpoints.loading')} /></div>
  {:else if !endpoints.view || (endpoints.view.error_code && items.length === 0)}
    <EmptyState icon="shuffle" title={t('endpoints.unreadEmpty')} />
  {:else if items.length === 0}
    <EmptyState icon="shuffle" title={t('endpoints.empty')} />
  {:else}
    <Table label={t('endpoints.title')} stickyEnd>
      <thead>
        <tr>
          <th>{t('endpoints.name')}</th>
          <th>{t('endpoints.profile')}</th>
          <th>{t('endpoints.listen')}</th>
          <th>{t('endpoints.protocol')}</th>
          <th>{t('endpoints.state')}</th>
          <th>{t('endpoints.traffic')}</th>
          <th>{t('endpoints.started')}</th>
          <th><span class="visually-hidden">{t('endpoints.actions')}</span></th>
        </tr>
      </thead>
      <tbody>
        {#each items as item (item.endpoint_id)}
          {@const state = shownState(item)}
          {@const served = isServed(item)}
          {@const routeReady = routeStateOf(item.profile_id) === routeState.ready}
          {@const last = latestForEndpoint(item.endpoint_id)}
          {@const recovering = profileRecovering(item.profile_id)}
          {@const checked = state === endpointState.ready ? checkedAddress(item) : undefined}
          <tr>
            <td title={item.endpoint_id}>{item.name || shortId(item.endpoint_id)}</td>
            <td title={item.profile_id}>{profileName(item.profile_id)}</td>
            <td class="text-code">{listen(item)}</td>
            <td>
              {protocolText(item.protocol)}
            </td>
            <td class="wrap state">
              <Badge tone={endpointTone[state]}>{t(`endpoints.state.${state}`)}</Badge>
              {#if item.error_code}
                <span class="note text-secondary">{codeText(item.error_code)}</span>
              {:else if last && isUnfinished(last)}
                <span class="note text-secondary">
                  {t('endpoints.lastUnfinished', {
                    kind: t(`operations.kind.${last.kind}`),
                    step: stepText(last.step)
                  })}
                </span>
              {:else if checked}
                <span class="note text-secondary">
                  {t('endpoints.checked', { ip: checked })}
                </span>
              {:else if last?.status === operationStatus.failed}
                <span class="note text-secondary">
                  {t('endpoints.lastFailed', {
                    kind: t(`operations.kind.${last.kind}`),
                    step: stepText(last.step)
                  })}{last.error_code ? ` ${codeText(last.error_code)}` : ''}
                </span>
              {/if}
            </td>
            <td>
              {#if item.metrics}
                <span class="traffic">
                  {t('endpoints.metrics', {
                    active: item.metrics.active_connections,
                    sent: bytesText(item.metrics.bytes_sent, locale()),
                    received: bytesText(item.metrics.bytes_received, locale())
                  })}
                </span>
                {#if item.metrics.failures > 0}
                  <span class="note text-secondary">
                    {t('endpoints.failures', { count: item.metrics.failures })}
                  </span>
                {/if}
              {:else}
                {t('common.empty')}
              {/if}
            </td>
            <td>
              {#if item.started_at}
                <time datetime={item.started_at}>{formatDateTime(item.started_at)}</time>
              {:else}
                {t('common.empty')}
              {/if}
            </td>
            <td>
              <div class="actions">
                {#if served}
                  <Button
                    size="sm"
                    variant="ghost"
                    icon="activity"
                    label={t('endpoints.check')}
                    disabled={mutationsLocked() || state !== endpointState.ready}
                    title={state === endpointState.ready
                      ? undefined
                      : t('endpoints.checkNeedsReady')}
                    onclick={() => check(item)}
                  />
                  <Button
                    size="sm"
                    variant="danger"
                    icon="stop"
                    disabled={mutationsLocked() ||
                      item.state === endpointState.starting ||
                      item.state === endpointState.stopping}
                    onclick={() => stop(item)}
                  >
                    {t('endpoints.stop')}
                  </Button>
                {:else}
                  <Button
                    size="sm"
                    variant="primary"
                    icon="play"
                    disabled={mutationsLocked() || !routeReady || !item.name || recovering}
                    title={routeReady ? undefined : t('endpoints.needsReadyRoute')}
                    onclick={() => start(item)}
                  >
                    {t('endpoints.start')}
                  </Button>
                {/if}
                {#if item.name && item.error_code !== controllerErrorCodes.endpointNotFound}
                  <Button
                    size="sm"
                    variant="ghost"
                    icon="key"
                    label={t('endpoints.credentials')}
                    disabled={rotatingNow(item)}
                    onclick={() => void reveal(item)}
                  />
                {/if}
                <Button
                  size="sm"
                  variant="ghost"
                  icon="trash"
                  label={t('endpoints.delete')}
                  disabled={served || !item.name || operatedOn(item)}
                  onclick={() => (deleting = item)}
                />
              </div>
            </td>
          </tr>
          {#if actionError?.endpointId === item.endpoint_id}
            <tr>
              <td colspan="8">
                <ErrorBanner error={actionError.error} title={t('endpoints.actionFailed')} />
              </td>
            </tr>
          {/if}
        {/each}
      </tbody>
    </Table>
  {/if}
</Card>

<p class="text-secondary footnote">{t('endpoints.footnote')}</p>

<Modal open={creating} title={t('endpoints.createTitle')} onclose={() => (creating = false)}>
  <form
    id="endpoint-form"
    class="form"
    onsubmit={(event) => {
      event.preventDefault();
      if (draftValid && !saving) void create();
    }}
  >
    <Field
      label={t('endpoints.name')}
      for="endpoint-name"
      hint={t('profiles.nameHint')}
      error={nameTaken ? t('endpoints.nameTaken') : undefined}
    >
      <TextInput
        id="endpoint-name"
        bind:value={draft.name}
        invalid={nameTaken}
        maxlength={nameLengthRange.max}
        autocomplete="off"
      />
    </Field>
    <Field
      label={t('endpoints.profile')}
      for="endpoint-profile"
      hint={routeSupported(draftProfile?.route) ? undefined : t('profiles.routeUnsupported')}
    >
      <Select id="endpoint-profile" bind:value={draft.profileId} options={profileOptions} />
    </Field>
    <SegmentedControl
      label={t('endpoints.protocol')}
      bind:value={draft.protocol}
      options={protocolOptions}
    />
    <Field
      label={t('endpoints.port')}
      for="endpoint-port"
      hint={t('endpoints.portHint', { min: proxyPortRange.min, max: proxyPortRange.max })}
      error={portTaken ? t('endpoints.portTaken') : undefined}
    >
      <TextInput
        id="endpoint-port"
        invalid={portTaken}
        type="number"
        inputmode="numeric"
        min={proxyPortRange.min}
        max={proxyPortRange.max}
        bind:value={draft.port}
      />
    </Field>
    {#if createError}
      <ErrorBanner error={createError} />
    {/if}
  </form>
  {#snippet footer()}
    <Button onclick={() => (creating = false)}>{t('common.cancel')}</Button>
    <Button
      type="submit"
      form="endpoint-form"
      variant="primary"
      busy={saving}
      disabled={!draftValid || saving}
    >
      {t('endpoints.create')}
    </Button>
  {/snippet}
</Modal>

<Modal
  open={deleting !== null}
  tone="critical"
  icon="trash"
  title={t('endpoints.deleteTitle', { name: deleting?.name ?? '' })}
  description={t('endpoints.deleteBody')}
  onclose={() => (deleting = null)}
>
  {#snippet footer()}
    <Button onclick={() => (deleting = null)}>{t('common.cancel')}</Button>
    <Button
      variant="danger"
      disabled={deleting !== null && operatedOn(deleting)}
      onclick={confirmDelete}>{t('endpoints.delete')}</Button
    >
  {/snippet}
</Modal>

<Modal
  open={revealing !== null}
  icon="key"
  title={t('endpoints.credentialsTitle', { name: revealing?.name ?? '' })}
  description={t('endpoints.credentialsBody')}
  onclose={closeCredentials}
>
  {#if credentialsError}
    <ErrorBanner error={credentialsError} />
  {:else if !credentials || !revealing}
    <Loading label={t('common.loading')} lines={1} />
  {:else}
    <dl class="credentials">
      <dt>{t('endpoints.protocol')}</dt>
      <dd>
        {protocolText(revealing.protocol)}
      </dd>
      <dt>{t('endpoints.listen')}</dt>
      <dd>
        <span class="text-code">{listen(revealing)}</span><CopyButton
          value={listen(revealing)}
          label={t('endpoints.listen')}
        />
      </dd>
      <dt>{t('endpoints.username')}</dt>
      <dd>
        <span class="text-code">{credentials.username}</span><CopyButton
          value={credentials.username}
          label={t('endpoints.username')}
        />
      </dd>
      <dt>{t('endpoints.password')}</dt>
      <dd>
        <span class="text-code"
          >{passwordShown ? credentials.password : t('endpoints.passwordHidden')}</span
        >
        <CopyButton value={credentials.password} label={t('endpoints.password')} />
        <Button
          size="xs"
          variant="ghost"
          icon={passwordShown ? 'eye-off' : 'eye'}
          label={passwordShown ? t('endpoints.hidePassword') : t('endpoints.showPassword')}
          aria-pressed={passwordShown}
          onclick={() => (passwordShown = !passwordShown)}
        />
      </dd>
      {#if isProxyProtocol(revealing.protocol)}
        <dt>{t('endpoints.proxyUrl')}</dt>
        <dd>
          <span class="text-code"
            >{proxyUrl(
              revealing.protocol,
              revealing,
              credentials.username,
              passwordShown
                ? encodeURIComponent(credentials.password)
                : t('endpoints.passwordHidden')
            )}</span
          >
          <CopyButton
            value={proxyUrl(
              revealing.protocol,
              revealing,
              credentials.username,
              encodeURIComponent(credentials.password)
            )}
            label={t('endpoints.proxyUrl')}
          />
        </dd>
      {/if}
    </dl>
  {/if}
  {#snippet footer()}
    {#if revealing}
      {@const item = revealing}
      <Button
        icon="refresh"
        disabled={mutationsLocked() || revealedServed}
        title={revealedServed ? t('endpoints.rotateNeedsStopped') : undefined}
        onclick={() => (rotating = item)}
      >
        {t('endpoints.rotate')}
      </Button>
    {/if}
    <Button onclick={closeCredentials}>{t('common.close')}</Button>
  {/snippet}
</Modal>

<Modal
  open={rotating !== null}
  tone="warning"
  icon="key"
  title={t('endpoints.rotateTitle', { name: rotating?.name ?? '' })}
  description={t('endpoints.rotateBody')}
  onclose={() => (rotating = null)}
>
  {#snippet footer()}
    <Button onclick={() => (rotating = null)}>{t('common.cancel')}</Button>
    <Button variant="primary" disabled={mutationsLocked()} onclick={confirmRotate}
      >{t('endpoints.rotate')}</Button
    >
  {/snippet}
</Modal>

<style>
  .loading {
    padding: var(--space-lg);
  }

  .actions {
    display: flex;
    align-items: center;
    justify-content: flex-end;
    gap: var(--space-xs);
  }

  .note {
    display: block;
    margin-top: 2px;
    font-size: 12px;
  }

  .state {
    min-width: 12rem;
  }

  .traffic {
    font-size: 12px;
    font-variant-numeric: tabular-nums;
  }

  .footnote {
    margin: 0;
    font-size: 12px;
  }

  .form {
    display: flex;
    flex-direction: column;
    gap: var(--space-md);
  }

  .credentials {
    display: grid;
    grid-template-columns: max-content minmax(0, 1fr);
    gap: 9px 16px;
    align-items: center;
    margin: 0;
    font-size: 13px;
  }

  .credentials dt {
    color: var(--color-text-secondary);
  }

  .credentials dd {
    display: flex;
    align-items: center;
    gap: var(--space-xs);
    margin: 0;
    min-width: 0;
    overflow-wrap: anywhere;
  }
</style>
