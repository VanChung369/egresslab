<script lang="ts">
  import { onDestroy, onMount, untrack } from 'svelte';
  import { page } from '$app/state';
  import { goto, replaceState } from '$app/navigation';
  import Button from '$lib/components/buttons/Button.svelte';
  import BulkActionBar from '$lib/components/data/BulkActionBar.svelte';
  import Card from '$lib/components/data/Card.svelte';
  import KeyValueList from '$lib/components/data/KeyValueList.svelte';
  import Table from '$lib/components/data/Table.svelte';
  import Tabs from '$lib/components/data/Tabs.svelte';
  import Banner from '$lib/components/feedback/Banner.svelte';
  import EmptyState from '$lib/components/feedback/EmptyState.svelte';
  import ErrorBanner from '$lib/components/feedback/ErrorBanner.svelte';
  import Loading from '$lib/components/feedback/Loading.svelte';
  import Field from '$lib/components/inputs/Field.svelte';
  import Icon from '$lib/components/icons/Icon.svelte';
  import Checkbox from '$lib/components/inputs/Checkbox.svelte';
  import SearchInput from '$lib/components/inputs/SearchInput.svelte';
  import SegmentedControl from '$lib/components/inputs/SegmentedControl.svelte';
  import Select from '$lib/components/inputs/Select.svelte';
  import TextInput from '$lib/components/inputs/TextInput.svelte';
  import Drawer from '$lib/components/overlays/Drawer.svelte';
  import Menu, { type MenuPoint } from '$lib/components/overlays/Menu.svelte';
  import MenuItem from '$lib/components/overlays/MenuItem.svelte';
  import MenuSeparator from '$lib/components/overlays/MenuSeparator.svelte';
  import Modal from '$lib/components/overlays/Modal.svelte';
  import CheckRow from '$lib/components/patterns/CheckRow.svelte';
  import RoutePath from '$lib/components/patterns/RoutePath.svelte';
  import SnippetTabs from '$lib/components/patterns/SnippetTabs.svelte';
  import Badge from '$lib/components/status/Badge.svelte';
  import CopyButton from '$lib/components/status/CopyButton.svelte';
  import { ApiError, controllerErrorCodes, toApiError } from '$lib/api/errors';
  import { apiConfig } from '$lib/api/config';
  import { getEndpointCredentials } from '$lib/api/services/proxy-endpoints';
  import PageHeader from '$lib/features/PageHeader.svelte';
  import {
    bytesText,
    codeText,
    endpointTone,
    routeTone,
    shortId,
    stepText
  } from '$lib/features/presentation';
  import { formatDateTime, locale, t } from '$lib/i18n/index.svelte';
  import { openCreateProxy } from '$lib/state/modals.svelte';
  import { startPolling } from '$lib/state/polling';
  import { hideLater } from '$lib/state/secrets';
  import {
    activeOperation,
    checkedAddress,
    latestForEndpoint,
    mutationsLocked,
    profileRecovering,
    submit,
    waitForOperation
  } from '$lib/state/operations.svelte';
  import {
    profileName,
    profileRoute,
    profilesState,
    routeStateOf
  } from '$lib/state/profiles.svelte';
  import {
    changeEndpointPort,
    endpointsState,
    isServed,
    refreshEndpoints,
    removeProxyEndpoint,
    shownState
  } from '$lib/state/proxy-endpoints.svelte';
  import {
    endpointRecoveryAllowsStart,
    policyFor,
    refreshPolicies
  } from '$lib/state/recovery-policies.svelte';
  import { isUnfinished, operationKind, operationStatus } from '$lib/types/operations';
  import { routeSupported, supportsAutomaticRecovery } from '$lib/types/profile';
  import {
    endpointState,
    endpointStates,
    isProxyProtocol,
    proxyPortRange,
    proxyProtocol,
    proxyProtocols,
    proxyUrlSchemes,
    type EndpointCredentials,
    type EndpointState,
    type EndpointStatus,
    type ProxyProtocol
  } from '$lib/types/proxy-endpoints';
  import { routeState } from '$lib/types/routes';

  const endpoints = endpointsState();
  const profiles = profilesState();
  onMount(() => startPolling(refreshPolicies));

  const running = $derived(activeOperation());
  const items = $derived(endpoints.view?.items ?? []);

  type DrawerTab = 'overview' | 'connection' | 'traffic' | 'diagnostics';
  let query = $state('');
  let protocolFilter = $state<'all' | ProxyProtocol>('all');
  let stateFilter = $state<'all' | EndpointState>('all');
  let selection = $state<string[]>([]);
  let stoppingSelected = $state(false);
  let batchBusy = $state(false);
  let batchError = $state<ApiError | null>(null);
  const batchLifetime = new AbortController();
  onDestroy(() => batchLifetime.abort());
  let inspectorId = $state<string>();
  let context = $state<{ id: string; point: MenuPoint }>();
  let inspectorTab = $state<DrawerTab>('overview');
  let handledUrl: URL | undefined;
  const inspected = $derived(items.find((item) => item.endpoint_id === inspectorId));

  let testingId = $state<string>();
  let checkTarget = $state(apiConfig.connectionCheckUrl);
  let checkBusy = $state(false);
  let checkError = $state<ApiError | null>(null);
  let checkResult = $state<string>();
  const testingEndpoint = $derived(items.find((item) => item.endpoint_id === testingId));
  const checkOptions = $derived(
    items
      .filter((item) => item.endpoint_id === testingId || shownState(item) === endpointState.ready)
      .map((item) => ({ value: item.endpoint_id, label: item.name || listen(item) }))
  );
  const canCheck = $derived(testingEndpoint && shownState(testingEndpoint) === endpointState.ready);
  const checkUrl = $derived.by(() => {
    const input = checkTarget.trim();
    try {
      const url = new URL(input);
      if (
        url.protocol === 'https:' &&
        !url.username &&
        !url.password &&
        !input.includes('#') &&
        url.href.length <= 2048
      )
        return url.href;
    } catch {
      return undefined;
    }
  });

  let deleting = $state<EndpointStatus | null>(null);
  let editingPort = $state<EndpointStatus | null>(null);
  let editedPort = $state('');
  let portError = $state<ApiError | null>(null);
  let portSaving = $state(false);
  let actionError = $state<{ endpointId: string; error: ApiError } | null>(null);

  let revealing = $state<EndpointStatus | null>(null);
  let credentials = $state<EndpointCredentials | null>(null);
  let credentialsError = $state<ApiError | null>(null);
  let passwordShown = $state(false);
  let rotating = $state<EndpointStatus | null>(null);

  $effect(() => {
    if (passwordShown) return hideLater(() => (passwordShown = false));
  });

  const nextPort = $derived(Number(editedPort));
  const editedPortTaken = $derived(
    items.some((item) => item.port === nextPort && item.endpoint_id !== editingPort?.endpoint_id)
  );
  const editedPortValid = $derived(
    editingPort &&
      !portSaving &&
      !editedPortTaken &&
      Number.isInteger(nextPort) &&
      nextPort >= proxyPortRange.min &&
      nextPort <= proxyPortRange.max &&
      items.some((item) => item.endpoint_id === editingPort?.endpoint_id && canEditPort(item))
  );

  const displayed = $derived(
    items.filter((item) => {
      const key = query.trim().toLowerCase();
      return (
        (protocolFilter === 'all' || item.protocol === protocolFilter) &&
        (stateFilter === 'all' || shownState(item) === stateFilter) &&
        (!key ||
          [item.name, profileName(item.profile_id), listen(item)].some((text) =>
            text.toLowerCase().includes(key)
          ))
      );
    })
  );

  const inspectorTabs = $derived(
    (['overview', 'connection', 'traffic', 'diagnostics'] as const).map((value) => ({
      value,
      label: t(`endpoints.detail.${value}`)
    }))
  );

  const selectedEndpoints = $derived(items.filter((item) => selection.includes(item.endpoint_id)));
  const startable = $derived(selectedEndpoints.filter(canStart));
  const stoppable = $derived(
    selectedEndpoints.filter(
      (item) =>
        isServed(item) &&
        item.state !== endpointState.starting &&
        item.state !== endpointState.stopping
    )
  );
  const testable = $derived(
    selectedEndpoints.filter((item) => shownState(item) === endpointState.ready)
  );
  const allSelected = $derived(
    displayed.length > 0 && displayed.every((item) => selection.includes(item.endpoint_id))
  );

  $effect(() => {
    const url = page.url;
    if (url === handledUrl) return;
    const params = url.searchParams;
    const endpoint = params.get('endpoint');
    const matched = endpoint ? items.find((item) => item.endpoint_id === endpoint) : undefined;
    if (matched) {
      const tabParam = params.get('tab');
      const nextTab: DrawerTab =
        tabParam === 'connection' || tabParam === 'traffic' || tabParam === 'diagnostics'
          ? tabParam
          : 'overview';
      const shouldTest = params.get('test') === '1';
      const showCredentials = params.get('credentials') === '1';
      handledUrl = url;
      replaceState('/endpoints', page.state);
      inspectorId = matched.endpoint_id;
      inspectorTab = nextTab;
      if (showCredentials && !matched.no_authentication) untrack(() => void reveal(matched));
      else if (shouldTest) untrack(() => check(matched));
    } else if (params.get('new') === '1' && profiles.loaded && !profiles.profilesError) {
      handledUrl = url;
      replaceState('/endpoints', page.state);
      untrack(() => openCreateProxy(params.get('profile') ?? undefined));
    }
  });

  async function act(endpointId: string, run: () => Promise<unknown>): Promise<void> {
    actionError = null;
    try {
      await run();
    } catch (error) {
      actionError = { endpointId, error: toApiError(error) };
    }
  }

  function canStart(item: EndpointStatus): boolean {
    const profile = profiles.profiles.find((profile) => profile.id === item.profile_id);
    return (
      !isServed(item) &&
      Boolean(item.name) &&
      profile !== undefined &&
      routeSupported(profile.route) &&
      routeStateOf(item.profile_id) === routeState.ready &&
      !profileRecovering(item.profile_id) &&
      endpointRecoveryAllowsStart(profile)
    );
  }

  function start(item: EndpointStatus): void {
    if (!canStart(item)) return;
    void act(item.endpoint_id, () =>
      submit({ kind: operationKind.startEndpoint, endpoint_id: item.endpoint_id })
    );
  }

  function stop(item: EndpointStatus): void {
    void act(item.endpoint_id, () =>
      submit({ kind: operationKind.stopEndpoint, endpoint_id: item.endpoint_id })
    );
  }

  function inspect(item: EndpointStatus, tab: DrawerTab = 'overview'): void {
    inspectorId = item.endpoint_id;
    inspectorTab = tab;
  }

  function handleRowClick(event: MouseEvent, item: EndpointStatus): void {
    const target = event.target as HTMLElement | null;
    if (target?.closest('button, a, input, label, [role="menu"]')) return;
    inspect(item);
  }

  function selectAllVisible(): void {
    const visible = displayed.map((item) => item.endpoint_id);
    selection = allSelected
      ? selection.filter((id) => !visible.includes(id))
      : [...new Set([...selection, ...visible])];
  }

  function selectEndpoint(id: string): void {
    selection = selection.includes(id)
      ? selection.filter((item) => item !== id)
      : [...selection, id];
  }

  async function runBatch(
    kind: 'start_endpoint' | 'stop_endpoint' | 'check_connection'
  ): Promise<void> {
    const targets =
      kind === operationKind.startEndpoint
        ? startable
        : kind === operationKind.stopEndpoint
          ? stoppable
          : testable;
    if (!targets.length || batchBusy || mutationsLocked()) return;
    stoppingSelected = false;
    batchBusy = true;
    batchError = null;
    try {
      for (const item of targets) {
        batchLifetime.signal.throwIfAborted();
        const endpoint_id = item.endpoint_id;
        const operation = await submit(
          kind === operationKind.checkConnection
            ? { kind, endpoint_id, check_url: apiConfig.connectionCheckUrl }
            : { kind, endpoint_id }
        );
        await waitForOperation(operation, batchLifetime.signal);
      }
      await refreshEndpoints();
    } catch (error) {
      if (!batchLifetime.signal.aborted) batchError = toApiError(error);
    } finally {
      batchBusy = false;
    }
  }

  function canEditPort(item: EndpointStatus): boolean {
    return Boolean(item.name && !isServed(item) && !operatedOn(item));
  }

  function openPortEditor(item: EndpointStatus): void {
    editingPort = item;
    editedPort = String(item.port);
    portError = null;
  }

  async function savePort(): Promise<void> {
    if (!editingPort || !editedPortValid) return;
    portSaving = true;
    portError = null;
    try {
      await changeEndpointPort(editingPort.endpoint_id, nextPort);
      editingPort = null;
    } catch (error) {
      portError = toApiError(error);
    } finally {
      portSaving = false;
    }
  }

  function check(item: EndpointStatus): void {
    testingId = item.endpoint_id;
    checkTarget = apiConfig.connectionCheckUrl;
    checkResult = undefined;
    checkError = null;
  }

  async function runCheck(): Promise<void> {
    if (!testingId || !canCheck || !checkUrl || checkBusy || mutationsLocked()) return;
    checkBusy = true;
    checkError = null;
    checkResult = undefined;
    try {
      const operation = await submit({
        kind: operationKind.checkConnection,
        endpoint_id: testingId,
        check_url: checkUrl
      });
      const result = await waitForOperation(operation, batchLifetime.signal);
      if (result.status === operationStatus.succeeded && result.egress_ip) {
        checkResult = result.egress_ip;
      } else {
        checkError = new ApiError(result.error_code ?? 'CONNECTION_CHECK_FAILED', '', 0);
      }
    } catch (error) {
      if (!batchLifetime.signal.aborted) checkError = toApiError(error);
    } finally {
      checkBusy = false;
    }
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

  function authenticationText(item: EndpointStatus): string {
    return t(item.no_authentication ? 'endpoints.wizard.authNone' : 'endpoints.managedCredentials');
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

  const operatedOn = (item: EndpointStatus) =>
    running?.endpoint_id === item.endpoint_id ||
    (running?.kind === operationKind.startProfileEndpoints &&
      running.profile_id === item.profile_id);

  const rotatingNow = (item: EndpointStatus) =>
    running?.kind === operationKind.rotateCredentials && running.endpoint_id === item.endpoint_id;

  const listen = (item: EndpointStatus) => `${item.listen_host}:${item.port}`;

  const protocolText = (protocol: string) =>
    isProxyProtocol(protocol) ? t(`endpoints.protocol.${protocol}`) : protocol || t('common.empty');

  const endpointSchemeUrl = (item: EndpointStatus) =>
    `${isProxyProtocol(item.protocol) ? proxyUrlSchemes[item.protocol] : proxyUrlSchemes[proxyProtocol.socks5]}://${listen(item)}`;

  const proxyUrl = (protocol: ProxyProtocol, item: EndpointStatus, user: string, secret: string) =>
    `${proxyUrlSchemes[protocol]}://${encodeURIComponent(user)}:${secret}@${listen(item)}`;
</script>

<PageHeader title={t('endpoints.title')} description={t('endpoints.description')}>
  {#snippet actions()}
    <Button icon="refresh" onclick={() => void refreshEndpoints()}>{t('common.refresh')}</Button>
    <Button
      icon="plus"
      variant="primary"
      disabled={!profiles.loaded || Boolean(profiles.profilesError)}
      onclick={() => openCreateProxy()}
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

<Card flush>
  <div class="toolbar">
    <div class="search-box">
      <SearchInput
        bind:value={query}
        placeholder={t('endpoints.search')}
        aria-label={t('endpoints.search')}
      />
    </div>
    <SegmentedControl
      label={t('endpoints.protocol')}
      bind:value={protocolFilter}
      options={[
        { value: 'all', label: t('endpoints.allProtocols') },
        ...proxyProtocols.map((value) => ({ value, label: t(`endpoints.protocol.${value}`) }))
      ]}
    />
    <Select
      compact
      bind:value={stateFilter}
      aria-label={t('endpoints.state')}
      options={[
        { value: 'all', label: t('endpoints.allStates') },
        ...endpointStates.map((value) => ({ value, label: t(`endpoints.state.${value}`) }))
      ]}
    />
    <span class="toolbar-spacer"></span>
    {#if endpoints.view && !endpoints.view.error_code}
      <span class="text-caption">
        {t('endpoints.countShown', { shown: displayed.length, total: items.length })}
      </span>
    {/if}
  </div>

  {#if selectedEndpoints.length}
    <BulkActionBar summary={t('endpoints.selected', { count: selectedEndpoints.length })}>
      <Button
        size="sm"
        icon="play"
        disabled={batchBusy || mutationsLocked() || !startable.length}
        onclick={() => void runBatch(operationKind.startEndpoint)}>{t('endpoints.start')}</Button
      >
      <Button
        size="sm"
        icon="stop"
        disabled={batchBusy || mutationsLocked() || !stoppable.length}
        onclick={() => (stoppingSelected = true)}>{t('endpoints.stop')}</Button
      >
      <Button
        size="sm"
        icon="activity"
        disabled={batchBusy || mutationsLocked() || !testable.length}
        onclick={() => void runBatch(operationKind.checkConnection)}>{t('endpoints.check')}</Button
      >
      <CopyButton
        label={t('endpoints.listen')}
        value={selectedEndpoints.map((item) => listen(item)).join('\n')}
      />
      <Button size="sm" variant="ghost" disabled={batchBusy} onclick={() => (selection = [])}
        >{t('endpoints.clearSelection')}</Button
      >
    </BulkActionBar>
  {/if}
  {#if batchError}<ErrorBanner error={batchError} />{/if}
  {#if !endpoints.loaded}
    <div class="loading"><Loading label={t('endpoints.loading')} /></div>
  {:else if !endpoints.view || (endpoints.view.error_code && items.length === 0)}
    <EmptyState icon="shuffle" title={t('endpoints.unreadEmpty')} />
  {:else if items.length === 0}
    <EmptyState icon="shuffle" title={t('endpoints.empty')} />
  {:else if displayed.length === 0}
    <EmptyState icon="search" title={t('endpoints.noMatches')} />
  {:else}
    <Table label={t('endpoints.title')} stickyEnd interactive>
      <thead>
        <tr>
          <th class="select-cell">
            <Checkbox
              checked={allSelected}
              onchange={selectAllVisible}
              aria-label={t('endpoints.selectVisible')}
            />
          </th>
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
        {#each displayed as item (item.endpoint_id)}
          {@const state = shownState(item)}
          {@const served = isServed(item)}
          {@const routeReady = routeStateOf(item.profile_id) === routeState.ready}
          {@const last = latestForEndpoint(item.endpoint_id)}
          {@const checked = state === endpointState.ready ? checkedAddress(item) : undefined}
          <tr
            class:open={inspectorId === item.endpoint_id}
            class:selected={selection.includes(item.endpoint_id)}
            onclick={(event) => handleRowClick(event, item)}
            oncontextmenu={(event) => {
              event.preventDefault();
              context = { id: item.endpoint_id, point: { x: event.clientX, y: event.clientY } };
            }}
          >
            <td class="select-cell">
              <Checkbox
                checked={selection.includes(item.endpoint_id)}
                onchange={() => selectEndpoint(item.endpoint_id)}
                aria-label={t('endpoints.selectOne', { name: item.name })}
              />
            </td>
            <td>
              <button
                class="resource-title"
                type="button"
                title={item.endpoint_id}
                onclick={() => inspect(item)}
              >
                <strong>{item.name || shortId(item.endpoint_id)}</strong>
                <span class="text-code-small text-muted" title={item.endpoint_id}
                  >{shortId(item.endpoint_id)}</span
                >
              </button>
            </td>
            <td class="wrap" title={item.profile_id}>{profileName(item.profile_id)}</td>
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
            <td class="wrap">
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
                    disabled={mutationsLocked() || !canStart(item)}
                    title={routeReady ? undefined : t('endpoints.needsReadyRoute')}
                    onclick={() => start(item)}
                  >
                    {t('endpoints.start')}
                  </Button>
                {/if}
                <Menu
                  label={t('common.actions')}
                  align="end"
                  contextPoint={context?.id === item.endpoint_id ? context.point : undefined}
                >
                  {#snippet trigger(props)}
                    <Button
                      {...props}
                      size="sm"
                      icon="more-horizontal"
                      label={t('common.actions')}
                    />
                  {/snippet}
                  <MenuItem icon="shuffle" onselect={() => inspect(item)}>
                    {t('endpoints.detail.overview')}
                  </MenuItem>
                  {#if !item.no_authentication}
                    <MenuItem
                      icon="key"
                      disabled={!item.name ||
                        item.error_code === controllerErrorCodes.endpointNotFound ||
                        rotatingNow(item)}
                      onselect={() => void reveal(item)}>{t('endpoints.credentials')}</MenuItem
                    >
                  {/if}
                  <MenuItem icon="activity" onselect={() => inspect(item, 'diagnostics')}>
                    {t('endpoints.detail.diagnostics')}
                  </MenuItem>
                  <MenuItem
                    icon="sliders"
                    disabled={!canEditPort(item)}
                    onselect={() => openPortEditor(item)}>{t('endpoints.editPort')}</MenuItem
                  >
                  <MenuItem
                    icon="activity"
                    disabled={mutationsLocked() || state !== endpointState.ready}
                    onselect={() => check(item)}>{t('endpoints.check')}</MenuItem
                  >
                  <MenuItem
                    icon="network"
                    onselect={() =>
                      void goto(`/topology?profile=${encodeURIComponent(item.profile_id)}`)}
                  >
                    {t('topology.title')}
                  </MenuItem>
                  <MenuSeparator />
                  <MenuItem
                    icon="trash"
                    danger
                    disabled={served || !item.name || operatedOn(item)}
                    onselect={() => (deleting = item)}>{t('endpoints.delete')}</MenuItem
                  >
                </Menu>
              </div>
            </td>
          </tr>
          {#if actionError?.endpointId === item.endpoint_id}
            <tr>
              <td colspan="9">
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

<Modal
  open={stoppingSelected}
  tone="warning"
  title={t('endpoints.stopSelected')}
  description={t('endpoints.stopSelectedBody')}
  onclose={() => (stoppingSelected = false)}
>
  {#snippet footer()}
    <Button onclick={() => (stoppingSelected = false)}>{t('common.cancel')}</Button>
    <Button
      variant="danger"
      disabled={batchBusy || mutationsLocked() || !stoppable.length}
      onclick={() => void runBatch(operationKind.stopEndpoint)}>{t('endpoints.stop')}</Button
    >
  {/snippet}
</Modal>

{#if inspected}
  {@const item = inspected}
  {@const state = shownState(item)}
  {@const rState = routeStateOf(item.profile_id)}
  {@const ready = rState === routeState.ready}
  {@const profile = profiles.profiles.find((profile) => profile.id === item.profile_id)}
  {@const served = isServed(item)}
  {@const last = latestForEndpoint(item.endpoint_id)}
  {@const checked = checkedAddress(item)}
  {@const profRoute = profileRoute(item.profile_id)}
  {@const exitIp = checked ?? profRoute.reservation?.egress_ipv4}
  {@const linkTone =
    state === endpointState.ready
      ? 'success'
      : state === endpointState.degraded
        ? 'warning'
        : state === endpointState.faulted
          ? 'critical'
          : 'neutral'}
  <Drawer
    open
    icon="plug"
    iconTone="accent"
    title={item.name}
    subtitle={endpointSchemeUrl(item)}
    copyValue={endpointSchemeUrl(item)}
    copyLabel={t('endpoints.listen')}
    onclose={() => (inspectorId = undefined)}
  >
    {#snippet badge()}
      <Badge tone={endpointTone[state]}>{t(`endpoints.state.${state}`)}</Badge>
    {/snippet}
    {#snippet header()}
      <Tabs tabs={inspectorTabs} label={t('endpoints.title')} bind:value={inspectorTab} />
    {/snippet}
    {#if actionError?.endpointId === item.endpoint_id}
      <ErrorBanner error={actionError.error} title={t('endpoints.actionFailed')} />
    {/if}
    {#if !supportsAutomaticRecovery(profile?.route) && policyFor(item.profile_id)?.enabled}
      <Banner tone="warning" title={t('profiles.recovery.unsupportedTitle')}>
        {t('profiles.recovery.unsupportedBody')}
      </Banner>
    {/if}

    {#if inspectorTab === 'overview'}
      {#if state === endpointState.stopped}
        <Banner tone="info" title={t('endpoints.state.stopped')}>
          {t('endpoints.drawer.stoppedNote', { listen: listen(item) })}
        </Banner>
      {:else if item.error_code}
        <Banner tone="warning" title={t(`endpoints.state.${state}`)}>
          {codeText(item.error_code)}
        </Banner>
      {/if}

      <div class="drawer-section">
        <span class="text-overline">{t('endpoints.drawer.routingPath')}</span>
        <RoutePath
          label={t('endpoints.drawer.routingPath')}
          hops={[
            {
              icon: 'plug',
              label: t('endpoints.title'),
              value: endpointSchemeUrl(item),
              mono: true,
              link: linkTone,
              status: { tone: endpointTone[state], label: t(`endpoints.state.${state}`) }
            },
            {
              icon: 'route',
              label: t('endpoints.profile'),
              value: profileName(item.profile_id),
              link:
                rState === routeState.ready
                  ? 'success'
                  : rState === routeState.attention
                    ? 'critical'
                    : 'neutral',
              status: { tone: routeTone[rState], label: t(`routes.state.${rState}`) }
            },
            {
              icon: 'globe',
              label: t('profiles.egress'),
              value: exitIp ?? t('profiles.egress.none'),
              mono: Boolean(exitIp),
              link: exitIp ? 'success' : 'neutral'
            }
          ]}
        />
      </div>

      <div class="drawer-section">
        <span class="text-overline">{t('endpoints.drawer.config')}</span>
        <KeyValueList
          items={[
            { label: t('endpoints.protocol'), value: protocolText(item.protocol) },
            { label: t('endpoints.listen'), value: listen(item), mono: true },
            { label: t('endpoints.authentication'), value: authenticationText(item) },
            {
              label: t('endpoints.started'),
              value: item.started_at ? formatDateTime(item.started_at) : t('common.empty')
            },
            { label: t('endpoints.drawer.id'), value: item.endpoint_id, mono: true }
          ]}
        />
      </div>
    {:else if inspectorTab === 'connection'}
      <SnippetTabs
        protocol={item.protocol}
        host={item.listen_host}
        port={item.port}
        endpointId={item.endpoint_id}
        noAuthentication={item.no_authentication}
      />
      <KeyValueList
        items={[
          { label: t('endpoints.listen'), value: listen(item), mono: true },
          { label: t('endpoints.protocol'), value: protocolText(item.protocol) },
          { label: t('endpoints.authentication'), value: authenticationText(item) }
        ]}
      />
      <div class="drawer-state">
        <Button icon="sliders" disabled={!canEditPort(item)} onclick={() => openPortEditor(item)}>
          {t('endpoints.editPort')}
        </Button>
        {#if !item.no_authentication}
          <Button
            icon="key"
            disabled={!item.name ||
              item.error_code === controllerErrorCodes.endpointNotFound ||
              rotatingNow(item)}
            onclick={() => void reveal(item)}>{t('endpoints.credentials')}</Button
          >
        {/if}
        <CopyButton value={listen(item)} label={t('endpoints.listen')} />
      </div>
    {:else if inspectorTab === 'traffic'}
      <KeyValueList
        items={[
          {
            label: t('traffic.breakdown.connections'),
            value: String(item.metrics?.active_connections ?? 0)
          },
          {
            label: t('traffic.breakdown.download'),
            value: item.metrics
              ? bytesText(item.metrics.bytes_received, locale())
              : t('common.empty')
          },
          {
            label: t('traffic.breakdown.upload'),
            value: item.metrics ? bytesText(item.metrics.bytes_sent, locale()) : t('common.empty')
          },
          {
            label: t('traffic.tile.failures'),
            value: String(item.metrics?.failures ?? 0)
          }
        ]}
      />
    {:else}
      <div class="checks-list">
        <CheckRow
          status={ready ? 'pass' : rState === routeState.attention ? 'fail' : 'pending'}
          title={t('profiles.route')}
          description={t(`routes.state.${rState}`)}
        />
        <CheckRow
          status={profRoute.tunnel?.namespace ? 'pass' : 'pending'}
          title={t('profiles.isolation')}
          description={profRoute.tunnel?.namespace ?? t('common.empty')}
        />
        <CheckRow
          status={exitIp ? 'pass' : 'pending'}
          title={t('profiles.egress')}
          description={exitIp ?? t('profiles.egress.none')}
        />
        <CheckRow
          status={profRoute.lease?.prepared ? 'pass' : 'pending'}
          title={t('profiles.lease')}
          description={profRoute.lease?.prepared
            ? t('profiles.lease.prepared')
            : t('profiles.lease.notPrepared')}
        />
      </div>
      <KeyValueList
        items={[
          {
            label: t('profiles.lastOperation'),
            value: last ? t(`operations.kind.${last.kind}`) : t('common.empty')
          },
          { label: t('profiles.egress'), value: checked ?? t('common.empty'), mono: true }
        ]}
      />
      {#if item.error_code || last?.error_code}
        <Banner tone="warning" title={t('endpoints.detail.diagnostics')}>
          {codeText(item.error_code ?? last?.error_code ?? '')}
        </Banner>
      {/if}
    {/if}

    {#snippet footer()}
      {#if served}
        <Button
          variant="danger"
          icon="stop"
          disabled={mutationsLocked() ||
            item.state === endpointState.starting ||
            item.state === endpointState.stopping}
          onclick={() => stop(item)}>{t('endpoints.stop')}</Button
        >
      {:else}
        <Button
          variant="primary"
          icon="play"
          disabled={mutationsLocked() || !canStart(item)}
          onclick={() => start(item)}>{t('endpoints.start')}</Button
        >
      {/if}
      <Button
        icon="activity"
        disabled={mutationsLocked() || !served || state !== endpointState.ready}
        onclick={() => check(item)}>{t('endpoints.check')}</Button
      >
      <div class="footer-links">
        <a class="resource-link" href={`/profiles?profile=${encodeURIComponent(item.profile_id)}`}>
          <Icon name="route" size={14} />
          {t('endpoints.profile')}
        </a>
        <a class="resource-link" href={`/topology?profile=${encodeURIComponent(item.profile_id)}`}>
          <Icon name="network" size={14} />
          {t('topology.title')}
        </a>
      </div>
    {/snippet}
  </Drawer>
{/if}

<Modal
  open={testingId !== undefined}
  dismissible={!checkBusy}
  title={t('endpoints.check')}
  description={t('endpoints.checkTargetHint')}
  onclose={() => (testingId = undefined)}
>
  <form
    id="endpoint-connection-check"
    class="form"
    onsubmit={(event) => {
      event.preventDefault();
      void runCheck();
    }}
  >
    <Field label={t('endpoints.title')} for="check-endpoint">
      <Select
        id="check-endpoint"
        value={testingId}
        options={checkOptions}
        disabled={checkBusy}
        onchange={(id) => {
          testingId = id;
          checkResult = undefined;
          checkError = null;
        }}
      />
    </Field>
    <Field
      label={t('endpoints.checkTarget')}
      for="check-target"
      error={checkTarget.trim() && !checkUrl ? t('endpoints.checkTargetInvalid') : undefined}
    >
      <TextInput
        id="check-target"
        type="url"
        bind:value={checkTarget}
        disabled={checkBusy}
        maxlength={2048}
        oninput={() => {
          checkResult = undefined;
          checkError = null;
        }}
      />
    </Field>
    {#if !canCheck}
      <Banner tone="info" title={t('endpoints.checkNeedsReady')} />
    {/if}
    {#if checkError}<ErrorBanner error={checkError} />{/if}
    {#if checkResult}
      <Banner tone="success" title={t('endpoints.checked', { ip: checkResult })} />
    {/if}
  </form>
  {#snippet footer()}
    <Button disabled={checkBusy} onclick={() => (testingId = undefined)}>{t('common.close')}</Button
    >
    <Button
      variant="primary"
      icon="activity"
      type="submit"
      form="endpoint-connection-check"
      busy={checkBusy}
      disabled={!canCheck || !checkUrl || mutationsLocked()}>{t('endpoints.check')}</Button
    >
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
  open={editingPort !== null}
  dismissible={!portSaving}
  title={t('endpoints.editPort')}
  description={t('endpoints.editPortBody')}
  onclose={() => (editingPort = null)}
>
  <form
    id="edit-endpoint-port"
    class="form"
    onsubmit={(event) => {
      event.preventDefault();
      void savePort();
    }}
  >
    <Field
      label={t('endpoints.port')}
      for="edited-port"
      error={editedPortTaken ? t('endpoints.portTaken') : undefined}
    >
      <TextInput
        id="edited-port"
        mono
        inputmode="numeric"
        bind:value={editedPort}
        disabled={portSaving}
        invalid={editedPortTaken}
      />
    </Field>
    {#if portError}<ErrorBanner error={portError} />{/if}
  </form>
  {#snippet footer()}
    <Button disabled={portSaving} onclick={() => (editingPort = null)}>{t('common.cancel')}</Button>
    <Button
      type="submit"
      form="edit-endpoint-port"
      variant="primary"
      busy={portSaving}
      disabled={!editedPortValid}>{t('common.save')}</Button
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
      <dd>{protocolText(revealing.protocol)}</dd>
      <dt>{t('endpoints.listen')}</dt>
      <dd>
        <span class="text-code">{listen(revealing)}</span>
        <CopyButton value={listen(revealing)} label={t('endpoints.listen')} />
      </dd>
      <dt>{t('endpoints.username')}</dt>
      <dd>
        <span class="text-code">{credentials.username}</span>
        <CopyButton value={credentials.username} label={t('endpoints.username')} secret />
      </dd>
      <dt>{t('endpoints.password')}</dt>
      <dd>
        <span class="text-code">
          {passwordShown ? credentials.password : t('endpoints.passwordHidden')}
        </span>
        <CopyButton value={credentials.password} label={t('endpoints.password')} secret />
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
          <span class="text-code">
            {proxyUrl(
              revealing.protocol,
              revealing,
              credentials.username,
              passwordShown
                ? encodeURIComponent(credentials.password)
                : t('endpoints.passwordHidden')
            )}
          </span>
          <CopyButton
            value={proxyUrl(
              revealing.protocol,
              revealing,
              credentials.username,
              encodeURIComponent(credentials.password)
            )}
            label={t('endpoints.proxyUrl')}
            secret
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
    <Button variant="primary" disabled={mutationsLocked()} onclick={confirmRotate}>
      {t('endpoints.rotate')}
    </Button>
  {/snippet}
</Modal>

<style>
  .toolbar {
    display: flex;
    align-items: center;
    gap: 8px;
    flex-wrap: wrap;
    padding: 12px 16px;
    border-bottom: 1px solid var(--color-border);
  }

  .search-box {
    width: 240px;
    max-width: 100%;
  }

  .toolbar-spacer {
    flex: 1 1 auto;
  }

  .select-cell {
    width: 34px;
  }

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
    min-width: 11rem;
    max-width: 16rem;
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
    gap: var(--space-lg);
  }

  .drawer-section {
    display: flex;
    flex-direction: column;
    gap: 10px;
  }

  .checks-list {
    display: flex;
    flex-direction: column;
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

  .drawer-state {
    display: flex;
    align-items: center;
    gap: 8px;
    flex-wrap: wrap;
  }

  .footer-links {
    display: flex;
    flex-wrap: wrap;
    align-items: center;
    gap: 8px;
    margin-left: auto;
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
  }

  .resource-link:hover {
    color: var(--color-text);
    background: var(--color-hover);
    border-color: var(--color-text-muted);
    text-decoration: none;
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
