<script lang="ts">
  import { onDestroy, onMount } from 'svelte';
  import { goto } from '$app/navigation';
  import Button from '$lib/components/buttons/Button.svelte';
  import AreaChart from '$lib/components/charts/AreaChart.svelte';
  import ChartLegend from '$lib/components/charts/ChartLegend.svelte';
  import Sparkline from '$lib/components/charts/Sparkline.svelte';
  import Card from '$lib/components/data/Card.svelte';
  import MetricTile from '$lib/components/data/MetricTile.svelte';
  import MetricTiles from '$lib/components/data/MetricTiles.svelte';
  import EmptyState from '$lib/components/feedback/EmptyState.svelte';
  import Banner from '$lib/components/feedback/Banner.svelte';
  import ErrorBanner from '$lib/components/feedback/ErrorBanner.svelte';
  import Loading from '$lib/components/feedback/Loading.svelte';
  import Icon from '$lib/components/icons/Icon.svelte';
  import Badge from '$lib/components/status/Badge.svelte';
  import StatusDot from '$lib/components/status/StatusDot.svelte';
  import { apiConfig } from '$lib/api/config';
  import { toApiError, type ApiError } from '$lib/api/errors';
  import PageHeader from '$lib/features/PageHeader.svelte';
  import RoutesFreshness from '$lib/features/RoutesFreshness.svelte';
  import {
    clockTime,
    eventText,
    incidentText,
    levelTone,
    rateText,
    subjectText
  } from '$lib/features/observability';
  import { bytesParts, codeText } from '$lib/features/presentation';
  import { formatDateTime, locale, t } from '$lib/i18n/index.svelte';
  import { routesPending, routesReadFresh } from '$lib/state/freshness';
  import { openAddWireGuard, openCreateProxy } from '$lib/state/modals.svelte';
  import { dashboard, topology } from '$lib/state/observability.svelte';
  import { startPolling } from '$lib/state/polling';
  import { mutationsLocked, submit, waitForOperation } from '$lib/state/operations.svelte';
  import { endpointsState, shownState } from '$lib/state/proxy-endpoints.svelte';
  import {
    liveTelemetry,
    startLiveTelemetry,
    telemetryIntervals
  } from '$lib/state/telemetry.svelte';
  import { trafficPoints } from '$lib/telemetry/traffic';
  import { incidentLevel, type Incident } from '$lib/types/dashboard';
  import { operationKind, operationStatus } from '$lib/types/operations';
  import { endpointState } from '$lib/types/proxy-endpoints';
  import { buildGraph } from '$lib/features/topology/graph';
  import EgressLanes from './EgressLanes.svelte';

  const millisecondsPerSecond = 1000;
  const gapSlots = 2.5;

  const read = dashboard.state;
  const map = topology.state;
  const live = liveTelemetry();
  const endpoints = endpointsState();
  const eligible = $derived(
    (endpoints.view?.items ?? []).filter((endpoint) => shownState(endpoint) === endpointState.ready)
  );
  const verificationLifetime = new AbortController();
  let verifying = $state(false);
  let verification = $state<{ passed: number; total: number }>();
  let verificationError = $state<ApiError | null>(null);
  onDestroy(() => verificationLifetime.abort());

  async function verifyWorkspace(): Promise<void> {
    if (mutationsLocked() || verifying || !eligible.length) return;
    const targets = eligible.map((endpoint) => endpoint.endpoint_id);
    verifying = true;
    verification = undefined;
    verificationError = null;
    let passed = 0;
    try {
      for (const id of targets) {
        verificationLifetime.signal.throwIfAborted();
        const operation = await submit({
          kind: operationKind.checkConnection,
          endpoint_id: id,
          check_url: apiConfig.connectionCheckUrl
        });
        const result = await waitForOperation(operation, verificationLifetime.signal);
        if (result.status === operationStatus.succeeded) passed++;
      }
      verification = { passed, total: targets.length };
      await dashboard.refresh();
    } catch (error) {
      if (!verificationLifetime.signal.aborted) verificationError = toApiError(error);
    } finally {
      verifying = false;
    }
  }

  onMount(() => {
    const traffic = startLiveTelemetry(telemetryIntervals.overview);
    const stops = [
      startPolling(dashboard.refresh, apiConfig.snapshotPollMs),
      startPolling(topology.refresh, apiConfig.snapshotPollMs),
      () => traffic.stop()
    ];
    return () => stops.forEach((stop) => stop());
  });

  const view = $derived(read.view);
  const fresh = $derived(routesReadFresh(view));
  const pending = $derived(routesPending(view));
  let attentionCard = $state<HTMLElement>();

  function showAttention(): void {
    const main = attentionCard?.closest('main');
    if (!attentionCard || !main) return;
    const top =
      main.scrollTop + attentionCard.getBoundingClientRect().top - main.getBoundingClientRect().top;
    main.scrollTo({ top, behavior: 'smooth' });
  }
  const graph = $derived(map.view ? buildGraph(map.view, routesReadFresh(map.view)) : null);

  const points = $derived(
    trafficPoints(live.series, live.resolutionS).map((point) => ({
      at: point.at,
      values: [point.download, point.upload]
    }))
  );
  const latest = $derived(points.at(-1));
  const to = $derived(
    Date.parse(live.current?.sampled_at ?? '') ||
      Math.max(
        0,
        ...live.series.flatMap((item) => item.samples.map((s) => Date.parse(s.sampled_at)))
      ) ||
      Date.now()
  );

  const throughput = $derived(view ? view.traffic.download + view.traffic.upload : 0);
  const throughputParts = $derived.by(() => {
    const parts = bytesParts(throughput, locale());
    return { value: parts.value, unit: t('observe.perSecond', { value: parts.unit }) };
  });

  const routeJudged = (incident: Incident) =>
    incident.code.startsWith('route.') ||
    (incident.code === 'endpoint.degraded' && !incident.error_code);
  const incidents = $derived(
    view?.incidents.filter((incident) => fresh || !routeJudged(incident)) ?? []
  );
  const errors = $derived(
    incidents.filter((incident) => incident.level === incidentLevel.error).length
  );
  const warnings = $derived(incidents.length - errors);

  const series = $derived([
    { label: t('chart.download'), series: 'download' as const },
    { label: t('chart.upload'), series: 'upload' as const }
  ]);

  const attention = (count: number) =>
    count > 0 ? t('overview.needAttention', { count }) : t('overview.allHealthy');

  function segmentsOf(healthy: number, problem: number, total: number) {
    const idle = Math.max(0, total - healthy - problem);
    return [
      ...Array.from({ length: Math.min(healthy, 12) }, () => 'ok'),
      ...Array.from({ length: Math.min(problem, 12) }, () => 'crit'),
      ...Array.from({ length: Math.min(idle, 12) }, () => 'idle')
    ];
  }

  function incidentHref(incident: Incident): string {
    if (incident.endpoint_id) {
      return `/endpoints?endpoint=${encodeURIComponent(incident.endpoint_id)}`;
    }
    if (incident.profile_id) {
      return `/profiles?profile=${encodeURIComponent(incident.profile_id)}`;
    }
    if (incident.runtime_id) return '/runtimes';
    return '/activity';
  }
</script>

<PageHeader title={t('overview.title')} description={t('overview.description')}>
  {#snippet actions()}
    <Button
      icon="shield-check"
      busy={verifying}
      disabled={mutationsLocked() || !eligible.length}
      title={!eligible.length ? t('overview.verifyNeedsEndpoint') : undefined}
      onclick={() => void verifyWorkspace()}>{t('overview.verifyAll')}</Button
    >
    <Button icon="shield-check" onclick={openAddWireGuard}>
      {t('tunnels.addWireGuard')}
    </Button>
    <Button icon="plus" variant="primary" onclick={() => openCreateProxy()}>
      {t('endpoints.create')}
    </Button>
  {/snippet}
</PageHeader>

{#if verificationError}
  <ErrorBanner error={verificationError} />
{:else if verification}
  <Banner
    tone={verification.passed === verification.total ? 'success' : 'warning'}
    title={t('overview.verifyResult', verification)}
  />
{/if}

{#if read.error}
  <ErrorBanner error={read.error} title={t('overview.loadFailed')} />
{:else if !pending}
  <RoutesFreshness {view} />
{/if}

{#if !read.loaded || pending}
  <Card>
    <Loading label={pending ? t('observe.routesReading') : t('overview.loading')} />
  </Card>
{:else if view}
  <div class="tiles-6">
    <MetricTiles min={150}>
      <MetricTile
        label={t('overview.tile.endpoints')}
        value={fresh ? view.endpoints.healthy : t('common.empty')}
        unit={t('overview.ofTotal', { total: view.endpoints.total })}
        onclick={() => goto('/endpoints')}
      >
        {#snippet context()}
          <StatusDot
            tone={!fresh ? 'neutral' : view.endpoints.problem > 0 ? 'critical' : 'success'}
          />
          {fresh ? attention(view.endpoints.problem) : t('overview.healthUnknown')}
        {/snippet}
        {#if fresh && view.endpoints.total > 0}
          <span class="segs" aria-hidden="true">
            {#each segmentsOf(view.endpoints.healthy, view.endpoints.problem, view.endpoints.total) as cls, i (i)}
              <span class={cls}></span>
            {/each}
          </span>
        {/if}
      </MetricTile>

      <MetricTile
        label={t('overview.tile.tunnels')}
        value={fresh ? view.tunnels.healthy : t('common.empty')}
        unit={t('overview.ofTotal', { total: view.tunnels.total })}
        onclick={() => goto('/tunnels')}
      >
        {#snippet context()}
          <StatusDot
            tone={!fresh ? 'neutral' : view.tunnels.problem > 0 ? 'critical' : 'success'}
          />
          {fresh ? attention(view.tunnels.problem) : t('overview.healthUnknown')}
        {/snippet}
        {#if fresh && view.tunnels.total > 0}
          <span class="segs" aria-hidden="true">
            {#each segmentsOf(view.tunnels.healthy, view.tunnels.problem, view.tunnels.total) as cls, i (i)}
              <span class={cls}></span>
            {/each}
          </span>
        {/if}
      </MetricTile>

      <MetricTile
        label={t('overview.tile.exitIps')}
        value={view.exit_ips.total}
        onclick={() => goto('/ip-intelligence')}
      >
        {#snippet context()}
          <StatusDot tone={fresh && view.exit_ips.healthy > 0 ? 'success' : 'neutral'} />
          {fresh
            ? t('overview.verified', { count: view.exit_ips.healthy })
            : t('overview.healthUnknown')}
        {/snippet}
      </MetricTile>

      <MetricTile
        label={t('overview.tile.throughput')}
        {...throughputParts}
        onclick={() => goto('/traffic')}
      >
        {#snippet context()}
          {t('overview.throughputSplit', {
            download: rateText(view.traffic.download),
            upload: rateText(view.traffic.upload)
          })}
        {/snippet}
        <Sparkline
          label={t('overview.tile.throughput')}
          values={points.map((point) => point.values[0] + point.values[1])}
        />
      </MetricTile>

      <MetricTile
        label={t('overview.tile.incidents')}
        value={incidents.length}
        onclick={showAttention}
      >
        {#snippet context()}
          <StatusDot tone={errors > 0 ? 'critical' : warnings > 0 ? 'warning' : 'success'} />
          {t('overview.incidentSplit', { errors, warnings })}
        {/snippet}
      </MetricTile>

      <MetricTile
        label={t('overview.tile.runtimes')}
        value={view.runtimes.healthy}
        unit={t('overview.ofTotal', { total: view.runtimes.total })}
        onclick={() => goto('/runtimes')}
      >
        {#snippet context()}
          <StatusDot
            tone={view.runtimes.healthy === view.runtimes.total && view.runtimes.total > 0
              ? 'success'
              : 'warning'}
          />
          {view.runtimes_observed_at
            ? t('overview.runtimesChecked', { time: clockTime(view.runtimes_observed_at) })
            : t('runtimes.notObserved')}
        {/snippet}
        {#if view.runtimes.total > 0}
          <span class="segs" aria-hidden="true">
            {#each segmentsOf(view.runtimes.healthy, view.runtimes.total - view.runtimes.healthy, view.runtimes.total) as cls, i (i)}
              <span class={cls}></span>
            {/each}
          </span>
        {/if}
      </MetricTile>
    </MetricTiles>
  </div>

  <div bind:this={attentionCard}>
    <Card title={t('overview.attention.title')} count={incidents.length} flush>
      {#snippet actions()}
        {#if errors > 0}
          <Badge tone="critical">{errors}</Badge>
        {/if}
        {#if warnings > 0}
          <Badge tone="warning">{warnings}</Badge>
        {/if}
        <Button size="sm" variant="ghost" onclick={() => void goto('/activity')}>
          {t('overview.recent.open')}
        </Button>
      {/snippet}

      {#if incidents.length === 0}
        {#if fresh && view.profiles.healthy > 0}
          <div class="all-ok">
            <span class="ok-icon"><Icon name="shield-check" size={20} /></span>
            <div class="ok-copy">
              <strong>{t('overview.attention.emptyTitle')}</strong>
              <span class="text-caption">{t('overview.attention.emptyBody')}</span>
            </div>
          </div>
        {:else if fresh}
          <EmptyState
            icon="route"
            title={t('overview.attention.noRoutes')}
            description={t('overview.attention.emptyBody')}
          />
        {:else}
          <EmptyState icon="shield-alert" title={t('overview.healthUnknown')} />
        {/if}
      {:else}
        <ul class="incidents">
          {#each incidents as incident, index (index)}
            {@const subject = subjectText(incident)}
            {@const isErr = incident.level === incidentLevel.error}
            <li class="incident-row">
              <span class={isErr ? 'inc-ic crit' : 'inc-ic warn'}>
                <Icon name={isErr ? 'x-circle' : 'alert-triangle'} size={18} />
              </span>
              <div class="inc-main">
                <div class="inc-title">
                  <strong>{incidentText(incident.code)}</strong>
                  <span class="text-caption {isErr ? 'text-critical' : 'text-warning'}">
                    {t(`observe.level.${incident.level}`)}
                  </span>
                </div>
                {#if incident.error_code}
                  <span class="text-secondary inc-reason" title={incident.error_code}>
                    {codeText(incident.error_code)}
                  </span>
                {/if}
              </div>
              <div class="inc-affected">
                {#if subject}
                  <span class="text-overline">{t('overview.affectedResource')}</span>
                  <a class="mchip" href={incidentHref(incident)}>
                    <StatusDot tone={isErr ? 'critical' : 'warning'} />
                    <span class="text-truncate">{subject}</span>
                  </a>
                {/if}
              </div>
              <div class="inc-actions">
                <Button size="sm" onclick={() => void goto(incidentHref(incident))}>
                  {t('profiles.diagnose')}
                </Button>
              </div>
            </li>
          {/each}
        </ul>
      {/if}
    </Card>
  </div>

  <Card title={t('overview.routes.title')} flush>
    {#snippet actions()}
      <span class="text-caption">{t('overview.routes.caption')}</span>
      <Button size="sm" icon="network" onclick={() => goto('/topology')}>
        {t('overview.routes.open')}
      </Button>
    {/snippet}
    {#if map.error}
      <div class="pad-16">
        <ErrorBanner error={map.error} title={t('topology.loadFailed')} />
      </div>
    {:else if !graph}
      <div class="pad-16">
        <Loading label={t('topology.loading')} lines={1} />
      </div>
    {:else}
      <EgressLanes {graph} />
    {/if}
  </Card>

  <div class="ovgrid">
    <Card title={t('overview.traffic.title')}>
      {#snippet actions()}
        <span class="text-caption">{t('overview.traffic.caption')}</span>
        <ChartLegend
          items={[
            {
              label: t('chart.download'),
              series: 'download',
              value: latest ? rateText(latest.values[0]) : undefined
            },
            {
              label: t('chart.upload'),
              series: 'upload',
              value: latest ? rateText(latest.values[1]) : undefined
            }
          ]}
        />
      {/snippet}
      {#if live.error}
        <div class="chart-notice">
          <ErrorBanner
            error={live.error}
            title={live.current?.sampled_at
              ? t('observe.notReadSince', { time: clockTime(live.current.sampled_at) })
              : t('traffic.loadFailed')}
          />
        </div>
      {/if}
      {#if !live.error || points.length > 0}
        <AreaChart
          {points}
          {series}
          from={to - live.windowS * millisecondsPerSecond}
          {to}
          gapMs={Math.max(live.resolutionS * millisecondsPerSecond, telemetryIntervals.slow) *
            gapSlots}
          label={t('chart.label')}
          emptyLabel={t('chart.empty')}
          tableLabel={t('chart.table')}
          timeLabel={t('chart.time')}
          formatValue={rateText}
          formatTime={(at) => clockTime(at)}
          height={210}
        />
      {/if}
    </Card>

    <Card title={t('overview.recent.title')} flush>
      {#snippet actions()}
        <Button size="sm" icon="file" onclick={() => goto('/activity')}>
          {t('overview.recent.open')}
        </Button>
      {/snippet}
      {#if view.recent.length === 0}
        <EmptyState icon="file" title={t('overview.recent.empty')} />
      {:else}
        <ul class="timeline">
          {#each view.recent as event (event.id)}
            {@const subject = subjectText(event)}
            <li class="tl-item">
              <time
                class="text-code-small text-muted"
                datetime={event.timestamp}
                title={formatDateTime(event.timestamp)}>{clockTime(event.timestamp)}</time
              >
              <span class="tl-dot">
                <StatusDot tone={levelTone[event.level]} />
              </span>
              <span class="recent-text">
                <span class="visually-hidden">{t(`observe.level.${event.level}`)}</span>
                <span class="text-truncate">{eventText(event.code)}</span>
                {#if subject}
                  <span class="text-caption text-truncate">{subject}</span>
                {/if}
              </span>
            </li>
          {/each}
        </ul>
      {/if}
    </Card>
  </div>
{/if}

<style>
  .tiles-6 :global(dl.tiles) {
    grid-template-columns: repeat(6, minmax(0, 1fr));
  }

  @media (max-width: 1600px) {
    .tiles-6 :global(dl.tiles) {
      grid-template-columns: repeat(3, minmax(0, 1fr));
    }
  }

  @media (max-width: 860px) {
    .tiles-6 :global(dl.tiles) {
      grid-template-columns: repeat(2, minmax(0, 1fr));
    }
  }

  .segs {
    display: flex;
    gap: 2px;
    height: 6px;
    margin-top: 8px;
  }

  .segs > span {
    flex: 1 1 0;
    min-width: 4px;
    border-radius: 2px;
    background: var(--color-border-strong);
  }

  .segs .ok {
    background: var(--color-success);
  }

  .segs .crit {
    background: var(--color-critical);
  }

  .all-ok {
    display: flex;
    align-items: center;
    gap: 12px;
    padding: 18px 16px;
  }

  .ok-icon {
    display: inline-grid;
    color: var(--color-success);
  }

  .ok-copy {
    display: flex;
    flex-direction: column;
    gap: 2px;
  }

  .incidents,
  .timeline {
    margin: 0;
    padding: 0;
    list-style: none;
  }

  .incident-row {
    display: grid;
    grid-template-columns: 22px minmax(0, 1.35fr) minmax(0, 1.15fr) auto;
    gap: 16px;
    align-items: center;
    padding: 14px 16px;
    border-top: 1px solid var(--color-border);
  }

  .incident-row:first-child {
    border-top: 0;
  }

  .inc-ic.crit {
    color: var(--color-critical);
  }

  .inc-ic.warn {
    color: var(--color-warning);
  }

  .inc-main {
    display: flex;
    flex-direction: column;
    gap: 3px;
    min-width: 0;
  }

  .inc-title {
    display: flex;
    align-items: center;
    gap: 8px;
    flex-wrap: wrap;
  }

  .inc-title strong {
    font-weight: 600;
  }

  .inc-reason {
    font-size: 12.5px;
    line-height: 18px;
  }

  .inc-affected {
    display: flex;
    flex-direction: column;
    gap: 6px;
    min-width: 0;
  }

  .mchip {
    display: inline-flex;
    align-items: center;
    gap: 6px;
    width: fit-content;
    max-width: 100%;
    height: 24px;
    padding: 0 8px;
    border-radius: 6px;
    border: 1px solid var(--color-border);
    background: var(--color-surface-raised);
    color: var(--color-text);
    font-family: var(--font-mono);
    font-size: 11.5px;
    text-decoration: none;
  }

  .mchip:hover {
    border-color: var(--color-border-strong);
    text-decoration: none;
  }

  .inc-actions {
    display: flex;
    justify-content: flex-end;
  }

  .pad-16 {
    padding: 16px;
  }

  .chart-notice {
    margin-bottom: var(--space-md);
  }

  .ovgrid {
    display: grid;
    grid-template-columns: minmax(0, 1.7fr) minmax(320px, 1fr);
    gap: var(--space-lg);
    align-items: start;
  }

  .timeline {
    display: flex;
    flex-direction: column;
    padding: 8px 16px;
  }

  .tl-item {
    position: relative;
    display: grid;
    grid-template-columns: 62px 20px minmax(0, 1fr);
    gap: 10px;
    align-items: start;
    padding: 7px 0;
  }

  .tl-item::before {
    content: '';
    position: absolute;
    left: 81px;
    top: 27px;
    bottom: -6px;
    width: 1px;
    background: var(--color-border);
  }

  .tl-item:last-child::before {
    display: none;
  }

  .tl-dot {
    position: relative;
    z-index: 1;
    display: grid;
    place-items: center;
    width: 20px;
    height: 20px;
    border-radius: 50%;
    background: var(--color-surface);
  }

  .recent-text {
    display: flex;
    flex-direction: column;
    min-width: 0;
    font-size: 13px;
  }

  @media (max-width: 1180px) {
    .incident-row {
      grid-template-columns: 22px minmax(0, 1fr);
    }
    .inc-affected,
    .inc-actions {
      grid-column: 2;
      justify-content: flex-start;
    }
  }

  @media (max-width: 1320px) {
    .ovgrid {
      grid-template-columns: minmax(0, 1fr);
    }
  }
</style>
