<script lang="ts">
  import { onMount } from 'svelte';
  import { goto } from '$app/navigation';
  import Button from '$lib/components/buttons/Button.svelte';
  import AreaChart from '$lib/components/charts/AreaChart.svelte';
  import ChartLegend from '$lib/components/charts/ChartLegend.svelte';
  import Sparkline from '$lib/components/charts/Sparkline.svelte';
  import Card from '$lib/components/data/Card.svelte';
  import MetricTile from '$lib/components/data/MetricTile.svelte';
  import MetricTiles from '$lib/components/data/MetricTiles.svelte';
  import EmptyState from '$lib/components/feedback/EmptyState.svelte';
  import ErrorBanner from '$lib/components/feedback/ErrorBanner.svelte';
  import Loading from '$lib/components/feedback/Loading.svelte';
  import Badge from '$lib/components/status/Badge.svelte';
  import StatusDot from '$lib/components/status/StatusDot.svelte';
  import { apiConfig } from '$lib/api/config';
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
  import { dashboard, topology } from '$lib/state/observability.svelte';
  import { startPolling } from '$lib/state/polling';
  import { endpointErrorCode } from '$lib/state/proxy-endpoints.svelte';
  import {
    liveTelemetry,
    startLiveTelemetry,
    telemetryIntervals
  } from '$lib/state/telemetry.svelte';
  import { trafficPoints } from '$lib/telemetry/traffic';
  import { incidentLevel, type Incident } from '$lib/types/dashboard';
  import { buildGraph } from '$lib/features/topology/graph';
  import EgressLanes from './EgressLanes.svelte';

  const millisecondsPerSecond = 1000;
  const gapSlots = 2.5;

  const read = dashboard.state;
  const map = topology.state;
  const live = liveTelemetry();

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

  // Only the content area scrolls: scrollIntoView would move the whole shell as well.
  function showAttention(): void {
    const main = attentionCard?.closest('main');
    if (!attentionCard || !main) return;
    const top =
      main.scrollTop + attentionCard.getBoundingClientRect().top - main.getBoundingClientRect().top;
    main.scrollTo({ top, behavior: 'smooth' });
  }
  const graph = $derived(
    map.view ? buildGraph(map.view, routesReadFresh(map.view), endpointErrorCode) : null
  );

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

  // With routes old or unread, what was judged from them is not shown: a route's state, and an
  // endpoint degraded on its route rather than by its own error code.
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
</script>

<PageHeader title={t('overview.title')} description={t('overview.description')}>
  {#snippet actions()}
    <Button icon="refresh" onclick={() => void dashboard.refresh()}>{t('common.refresh')}</Button>
  {/snippet}
</PageHeader>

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
  <MetricTiles min={150}>
    <MetricTile
      label={t('overview.tile.endpoints')}
      value={fresh ? view.endpoints.healthy : t('common.empty')}
      unit={t('overview.ofTotal', { total: view.endpoints.total })}
      onclick={() => goto('/endpoints')}
    >
      {#snippet context()}
        {fresh ? attention(view.endpoints.problem) : t('overview.healthUnknown')}
      {/snippet}
    </MetricTile>
    <MetricTile
      label={t('overview.tile.tunnels')}
      value={fresh ? view.tunnels.healthy : t('common.empty')}
      unit={t('overview.ofTotal', { total: view.tunnels.total })}
      onclick={() => goto('/tunnels')}
    >
      {#snippet context()}
        {fresh ? attention(view.tunnels.problem) : t('overview.healthUnknown')}
      {/snippet}
    </MetricTile>
    <MetricTile
      label={t('overview.tile.exitIps')}
      value={view.exit_ips.total}
      onclick={() => goto('/ip-intelligence')}
    >
      {#snippet context()}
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
        {view.runtimes_observed_at
          ? t('overview.runtimesChecked', { time: clockTime(view.runtimes_observed_at) })
          : t('runtimes.notObserved')}
      {/snippet}
    </MetricTile>
  </MetricTiles>

  <div bind:this={attentionCard}>
    <Card title={t('overview.attention.title')} count={incidents.length} flush>
      {#if incidents.length === 0}
        {#if fresh && view.profiles.healthy > 0}
          <EmptyState
            icon="shield-check"
            title={t('overview.attention.emptyTitle')}
            description={t('overview.attention.emptyBody')}
          />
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
            <li>
              <Badge tone={incident.level === incidentLevel.error ? 'critical' : 'warning'}>
                {t(`observe.level.${incident.level}`)}
              </Badge>
              <span class="incident-text">
                <strong>{incidentText(incident.code)}</strong>
                {#if subject}
                  <span class="text-secondary">{subject}</span>
                {/if}
              </span>
              {#if incident.error_code}
                <span class="text-secondary reason" title={incident.error_code}>
                  {codeText(incident.error_code)}
                </span>
              {/if}
            </li>
          {/each}
        </ul>
      {/if}
    </Card>
  </div>

  <Card title={t('overview.routes.title')}>
    {#snippet actions()}
      <span class="text-caption">{t('overview.routes.caption')}</span>
      <Button size="sm" icon="network" onclick={() => goto('/topology')}>
        {t('overview.routes.open')}
      </Button>
    {/snippet}
    {#if map.error}
      <ErrorBanner error={map.error} title={t('topology.loadFailed')} />
    {:else if !graph}
      <Loading label={t('topology.loading')} lines={1} />
    {:else}
      <EgressLanes {graph} />
    {/if}
  </Card>

  <div class="row">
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
        <ul class="recent">
          {#each view.recent as event (event.id)}
            {@const subject = subjectText(event)}
            <li>
              <time
                class="text-code-small text-secondary"
                datetime={event.timestamp}
                title={formatDateTime(event.timestamp)}>{clockTime(event.timestamp)}</time
              >
              <StatusDot tone={levelTone[event.level]} />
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
  .incidents,
  .recent {
    margin: 0;
    padding: 0;
    list-style: none;
  }

  .incidents li {
    display: grid;
    grid-template-columns: 96px minmax(0, 1fr) minmax(0, auto);
    gap: var(--space-md);
    align-items: center;
    min-height: 44px;
    padding: 6px var(--space-lg);
    border-bottom: 1px solid var(--color-border);
  }

  .incidents li:last-child,
  .recent li:last-child {
    border-bottom: 0;
  }

  .incident-text {
    display: flex;
    flex-wrap: wrap;
    align-items: baseline;
    gap: var(--space-sm);
    min-width: 0;
    font-size: 13px;
  }

  .incident-text strong {
    font-weight: 500;
  }

  .reason {
    max-width: 420px;
    font-size: 12px;
    text-align: right;
  }

  .chart-notice {
    margin-bottom: var(--space-md);
  }

  .row {
    display: grid;
    grid-template-columns: minmax(0, 1.6fr) minmax(0, 1fr);
    gap: var(--space-lg);
    align-items: start;
  }

  .recent li {
    display: grid;
    grid-template-columns: 64px 8px minmax(0, 1fr);
    gap: var(--space-md);
    align-items: center;
    min-height: 44px;
    padding: 4px var(--space-lg);
    border-bottom: 1px solid var(--color-border);
  }

  .recent-text {
    display: flex;
    flex-direction: column;
    min-width: 0;
    font-size: 13px;
  }

  @media (max-width: 1100px) {
    .row {
      grid-template-columns: minmax(0, 1fr);
    }
  }
</style>
