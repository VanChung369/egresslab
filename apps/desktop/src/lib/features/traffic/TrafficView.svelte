<script lang="ts">
  import { onMount, untrack } from 'svelte';
  import AreaChart from '$lib/components/charts/AreaChart.svelte';
  import ChartLegend from '$lib/components/charts/ChartLegend.svelte';
  import ShareBar from '$lib/components/charts/ShareBar.svelte';
  import Sparkline from '$lib/components/charts/Sparkline.svelte';
  import Card from '$lib/components/data/Card.svelte';
  import CellTitle from '$lib/components/data/CellTitle.svelte';
  import MetricTile from '$lib/components/data/MetricTile.svelte';
  import MetricTiles from '$lib/components/data/MetricTiles.svelte';
  import Table from '$lib/components/data/Table.svelte';
  import Banner from '$lib/components/feedback/Banner.svelte';
  import EmptyState from '$lib/components/feedback/EmptyState.svelte';
  import ErrorBanner from '$lib/components/feedback/ErrorBanner.svelte';
  import Chip from '$lib/components/inputs/Chip.svelte';
  import SegmentedControl from '$lib/components/inputs/SegmentedControl.svelte';
  import Select from '$lib/components/inputs/Select.svelte';
  import Badge from '$lib/components/status/Badge.svelte';
  import { apiConfig } from '$lib/api/config';
  import PageHeader from '$lib/features/PageHeader.svelte';
  import { clockTime, rateText } from '$lib/features/observability';
  import { bytesParts, bytesText, endpointTone } from '$lib/features/presentation';
  import { formatNumber } from '$lib/i18n/format';
  import { locale, t } from '$lib/i18n/index.svelte';
  import { startPolling } from '$lib/state/polling';
  import { profileName, profilesState } from '$lib/state/profiles.svelte';
  import { endpointName, endpointsState, shownState } from '$lib/state/proxy-endpoints.svelte';
  import { runtimeLabel, runtimeState } from '$lib/state/runtime.svelte';
  import {
    clearHistory,
    liveTelemetry,
    refreshHistory,
    startLiveTelemetry,
    telemetryHistory,
    telemetryIntervals
  } from '$lib/state/telemetry.svelte';
  import { trafficPoints, transferredByEndpoint } from '$lib/telemetry/traffic';
  import { isProxyProtocol, proxyProtocols } from '$lib/types/proxy-endpoints';
  import { metricsRange, type ListenerMeta, type MetricsRange } from '$lib/types/telemetry';

  const all = 'all';
  const millisecondsPerSecond = 1000;
  // Live samples may be a slow poll apart (read while another range was shown), not one slot.
  const gapSlots = 2.5;
  const sparkPoints = 40;

  const live = liveTelemetry();
  const history = telemetryHistory();
  const endpoints = endpointsState();
  const profiles = profilesState();
  const runtimes = runtimeState();

  let range = $state<MetricsRange>(metricsRange.live);
  let runtime = $state(all);
  let profile = $state(all);
  let endpoint = $state(all);
  let protocol = $state(all);

  let subscription: ReturnType<typeof startLiveTelemetry> | undefined;

  onMount(() => {
    subscription = startLiveTelemetry(telemetryIntervals.live);
    return () => subscription?.stop();
  });

  // The tiles and the table read the live counters in every range; only Live needs them each second.
  // untrack: the first read runs inside the effect and writes the history state it reads.
  $effect(() => {
    const picked = range;
    subscription?.retime(
      picked === metricsRange.live ? telemetryIntervals.live : telemetryIntervals.slow
    );
    if (picked === metricsRange.live) return;
    const stop = untrack(() =>
      startPolling((quiet) => refreshHistory(picked, quiet), apiConfig.historyPollMs)
    );
    return () => {
      stop();
      clearHistory();
    };
  });

  const filtered = $derived(
    runtime !== all || profile !== all || endpoint !== all || protocol !== all
  );

  const include = $derived(
    (meta: ListenerMeta) =>
      (runtime === all || meta.runtime_id === runtime) &&
      (profile === all || meta.profile_id === profile) &&
      (endpoint === all || meta.endpoint_id === endpoint) &&
      (protocol === all || meta.protocol === protocol)
  );

  const isLive = $derived(range === metricsRange.live);
  const source = $derived(
    isLive
      ? {
          series: live.series,
          resolutionS: live.resolutionS,
          windowS: live.windowS,
          sampledAt: live.current?.sampled_at,
          omitted: live.omitted
        }
      : {
          series: history.view?.series ?? [],
          resolutionS: history.view?.resolution_s ?? 60,
          windowS: history.view?.window_s ?? 3600,
          sampledAt: history.view?.sampled_at,
          omitted: history.view?.omitted ?? 0
        }
  );

  const to = $derived(
    Date.parse(source.sampledAt ?? '') ||
      Math.max(
        0,
        ...source.series.flatMap((item) => item.samples.map((s) => Date.parse(s.sampled_at)))
      ) ||
      Date.now()
  );
  const from = $derived(to - source.windowS * millisecondsPerSecond);

  const points = $derived(
    trafficPoints(source.series, source.resolutionS, include).map((point) => ({
      at: point.at,
      values: [point.download, point.upload]
    }))
  );
  const latest = $derived(points.at(-1));
  // The tiles read now in every range, so their sparklines follow the live counters.
  const livePoints = $derived(
    isLive
      ? points
      : trafficPoints(live.series, live.resolutionS, include).map((point) => ({
          at: point.at,
          values: [point.download, point.upload]
        }))
  );

  const current = $derived((live.current?.items ?? []).filter(include));
  const sum = (pick: (item: (typeof current)[number]) => number) =>
    current.reduce((total, item) => total + pick(item), 0);

  const totals = $derived(live.current?.totals);
  const download = $derived(sum((item) => item.rate?.download ?? 0));
  const upload = $derived(sum((item) => item.rate?.upload ?? 0));
  const active = $derived(sum((item) => item.active_connections));
  const accepts = $derived(sum((item) => item.rate?.accepts ?? 0));
  const failuresRate = $derived(sum((item) => item.rate?.failures ?? 0));
  // Unfiltered, the controller's totals count every listener since it started, the ended ones too;
  // a filter can only count the listeners served now.
  const failures = $derived(filtered || !totals ? sum((item) => item.failures) : totals.failures);
  const sent = $derived(filtered || !totals ? sum((item) => item.bytes_sent) : totals.bytes_sent);
  const received = $derived(
    filtered || !totals ? sum((item) => item.bytes_received) : totals.bytes_received
  );

  // After a failed read the counters shown are the last ones read, not the current ones.
  const nowText = $derived(
    !live.error
      ? t('traffic.now')
      : live.current?.sampled_at
        ? t('observe.notReadSince', { time: clockTime(live.current.sampled_at) })
        : t('observe.unread')
  );
  const unread = $derived(Boolean(live.error) && !live.current);

  const rateParts = (value: number) => {
    if (unread) return { value: t('common.empty') };
    const parts = bytesParts(value, locale());
    return { value: parts.value, unit: t('observe.perSecond', { value: parts.unit }) };
  };
  const number = (value: number, digits = 0) =>
    formatNumber(value, locale(), { maximumFractionDigits: digits });
  const counted = (value: number, digits = 0) =>
    unread ? t('common.empty') : number(value, digits);

  // Its own derived: on Hour and Day the rows follow each live read, the bytes only the history.
  const moved = $derived(transferredByEndpoint(source.series, from, include));
  const rows = $derived.by(() => {
    const ids = new Set([...moved.keys(), ...current.map((item) => item.endpoint_id)]);
    const total = [...moved.values()].reduce((s, m) => s + m.download + m.upload, 0);
    return [...ids]
      .map((id) => {
        const status = endpoints.view?.items.find((item) => item.endpoint_id === id);
        const bytes = moved.get(id) ?? { download: 0, upload: 0 };
        return {
          id,
          status,
          download: bytes.download,
          upload: bytes.upload,
          share: total > 0 ? (bytes.download + bytes.upload) / total : 0,
          total,
          connections: current
            .filter((item) => item.endpoint_id === id)
            .reduce((s, item) => s + item.active_connections, 0)
        };
      })
      .sort((a, b) => b.share - a.share || a.id.localeCompare(b.id));
  });

  const metas = $derived([...source.series, ...(live.current?.items ?? [])]);
  const unique = (values: (string | undefined)[]) => [
    ...new Set(values.filter((value): value is string => Boolean(value)))
  ];

  const rangeOptions = $derived([
    { value: metricsRange.live as MetricsRange, label: t('traffic.range.live') },
    { value: metricsRange.hour as MetricsRange, label: t('traffic.range.hour') },
    { value: metricsRange.day as MetricsRange, label: t('traffic.range.day') }
  ]);
  const runtimeOptions = $derived([
    { value: all, label: t('traffic.filter.allRuntimes') },
    ...unique([
      ...(runtimes.config?.runtimes.map((item) => item.id) ?? []),
      ...metas.map((item) => item.runtime_id)
    ]).map((id) => ({ value: id, label: runtimeLabel(id) }))
  ]);
  const profileOptions = $derived([
    { value: all, label: t('traffic.filter.allProfiles') },
    ...unique([
      ...profiles.profiles.map((item) => item.id),
      ...metas.map((item) => item.profile_id)
    ]).map((id) => ({ value: id, label: profileName(id) }))
  ]);
  const endpointOptions = $derived([
    { value: all, label: t('traffic.filter.allEndpoints') },
    ...unique([
      ...(endpoints.view?.items.map((item) => item.endpoint_id) ?? []),
      ...metas.map((item) => item.endpoint_id)
    ]).map((id) => ({ value: id, label: endpointName(id) }))
  ]);
  const protocolOptions = $derived([
    { value: all, label: t('traffic.filter.allProtocols') },
    ...proxyProtocols.map((value) => ({ value, label: t(`endpoints.protocol.${value}`) }))
  ]);

  const endpointsRead = $derived(endpoints.loaded && !endpoints.error && endpoints.view !== null);
  const breakdownError = $derived(isLive ? live.error : history.error || live.error);

  const chartError = $derived(isLive ? live.error : history.error);
  const chartLoaded = $derived(isLive ? live.loaded : history.loaded);
  const formatTime = $derived((at: number) => clockTime(at, isLive));
  const series = $derived([
    { label: t('chart.download'), series: 'download' as const },
    { label: t('chart.upload'), series: 'upload' as const }
  ]);
</script>

<PageHeader title={t('traffic.title')} description={t('traffic.description')}>
  {#snippet actions()}
    <SegmentedControl bind:value={range} options={rangeOptions} label={t('traffic.range')} />
  {/snippet}
</PageHeader>

<div class="filters-wrap">
  <div class="scope-chips" role="group" aria-label={t('traffic.filter.endpoint')}>
    <Chip selected={endpoint === all} onclick={() => (endpoint = all)}>
      {t('traffic.filter.allEndpoints')}
    </Chip>
    {#each endpoints.view?.items ?? [] as item (item.endpoint_id)}
      {#if item.name}
        <Chip
          selected={endpoint === item.endpoint_id}
          onclick={() => (endpoint = item.endpoint_id)}
        >
          {item.name}
        </Chip>
      {/if}
    {/each}
  </div>
  <div class="filters">
    <Select
      compact
      bind:value={runtime}
      options={runtimeOptions}
      aria-label={t('traffic.filter.runtime')}
    />
    <Select
      compact
      bind:value={profile}
      options={profileOptions}
      aria-label={t('traffic.filter.profile')}
    />
    <Select
      compact
      bind:value={endpoint}
      options={endpointOptions}
      aria-label={t('traffic.filter.endpoint')}
    />
    <Select
      compact
      bind:value={protocol}
      options={protocolOptions}
      aria-label={t('traffic.filter.protocol')}
    />
  </div>
</div>

<Banner tone="info" title={t('traffic.caveatTitle')}>{t('traffic.caveat')}</Banner>

{#if live.error}
  <ErrorBanner error={live.error} title={t('traffic.loadFailed')} />
{/if}
{#if !isLive && history.error}
  <ErrorBanner error={history.error} title={t('traffic.historyFailed')} />
{/if}
{#if source.omitted > 0}
  <Banner tone="warning" title={t('traffic.omitted', { count: source.omitted })} />
{/if}

<MetricTiles min={150}>
  <MetricTile label={t('traffic.tile.download')} {...rateParts(download)}>
    {#snippet context()}
      <span class="key-bar rx" aria-hidden="true"></span>
      {nowText}
    {/snippet}
    <Sparkline
      label={t('chart.download')}
      series="download"
      values={livePoints.slice(-sparkPoints).map((point) => point.values[0])}
    />
  </MetricTile>
  <MetricTile label={t('traffic.tile.upload')} {...rateParts(upload)}>
    {#snippet context()}
      <span class="key-bar tx" aria-hidden="true"></span>
      {nowText}
    {/snippet}
    <Sparkline
      label={t('chart.upload')}
      series="upload"
      values={livePoints.slice(-sparkPoints).map((point) => point.values[1])}
    />
  </MetricTile>
  <MetricTile label={t('traffic.tile.active')} value={counted(active)}>
    {#snippet context()}{nowText}{/snippet}
  </MetricTile>
  <MetricTile label={t('traffic.tile.accepts')} value={counted(accepts, 1)}>
    {#snippet context()}
      <span class="key-bar acc" aria-hidden="true"></span>
      {nowText}
    {/snippet}
  </MetricTile>
  <MetricTile label={t('traffic.tile.failures')} value={counted(failures)}>
    {#snippet context()}
      {live.error ? nowText : t('traffic.failuresNow', { rate: number(failuresRate, 1) })}
    {/snippet}
  </MetricTile>
  <MetricTile
    label={t('traffic.tile.total')}
    {...unread ? { value: t('common.empty') } : bytesParts(sent + received, locale())}
  >
    {#snippet context()}
      {#if !unread}
        <span>
          {t('traffic.split', {
            download: bytesText(received, locale()),
            upload: bytesText(sent, locale())
          })}
        </span>
      {/if}
    {/snippet}
    <span class="text-caption">
      {live.error ? nowText : filtered ? t('traffic.servedSinceStart') : t('traffic.sinceStart')}
    </span>
  </MetricTile>
</MetricTiles>

<Card title={t('traffic.chart.title')}>
  {#snippet actions()}
    <span class="text-caption">{t(`traffic.chart.${range}`)}</span>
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
  {#if chartError && points.length === 0}
    <EmptyState icon="activity" title={t('observe.unread')} />
  {:else if !chartLoaded}
    <div class="placeholder" aria-busy="true"></div>
  {:else}
    <AreaChart
      {points}
      {series}
      {from}
      {to}
      gapMs={Math.max(source.resolutionS * millisecondsPerSecond, telemetryIntervals.slow) *
        gapSlots}
      label={t('chart.label')}
      emptyLabel={t('chart.empty')}
      tableLabel={t('chart.table')}
      timeLabel={t('chart.time')}
      formatValue={rateText}
      {formatTime}
      height={260}
    />
  {/if}
</Card>

<Card title={t('traffic.breakdown.title')} flush>
  {#snippet actions()}
    <span class="text-caption">{t('traffic.breakdown.caption')}</span>
  {/snippet}
  {#if rows.length === 0}
    <EmptyState
      icon="activity"
      title={breakdownError ? t('observe.unread') : t('traffic.breakdown.empty')}
    />
  {:else}
    <Table label={t('traffic.breakdown.title')}>
      <thead>
        <tr>
          <th>{t('traffic.breakdown.endpoint')}</th>
          <th>{t('traffic.breakdown.status')}</th>
          <th class="numeric">{t('traffic.breakdown.connections')}</th>
          <th class="numeric">{t('traffic.breakdown.download')}</th>
          <th class="numeric">{t('traffic.breakdown.upload')}</th>
          <th>{t('traffic.breakdown.share')}</th>
        </tr>
      </thead>
      <tbody>
        {#each rows as row (row.id)}
          {@const percent = formatNumber(row.share * 100, locale(), { maximumFractionDigits: 1 })}
          <tr>
            <td title={row.id}>
              {#if row.status}
                <CellTitle
                  title={row.status.name || row.id}
                  subtitle={`${row.status.listen_host}:${row.status.port} · ${isProxyProtocol(row.status.protocol) ? t(`endpoints.protocol.${row.status.protocol}`) : row.status.protocol}`}
                />
              {:else if endpointsRead}
                <CellTitle title={row.id} subtitle={t('traffic.breakdown.deleted')} />
              {:else}
                <CellTitle title={row.id} />
              {/if}
            </td>
            <td>
              {#if row.status}
                {@const state = shownState(row.status)}
                <Badge tone={endpointTone[state]}>{t(`endpoints.state.${state}`)}</Badge>
              {:else if endpointsRead}
                <Badge>{t('traffic.breakdown.deleted')}</Badge>
              {:else}
                <span class="text-secondary">{t('common.empty')}</span>
              {/if}
            </td>
            <td class="numeric">{counted(row.connections)}</td>
            <td class="numeric">{bytesText(row.download, locale())}</td>
            <td class="numeric">{bytesText(row.upload, locale())}</td>
            <td>
              <span class="share">
                <ShareBar
                  label={t('traffic.breakdown.shareLabel', { percent: `${percent}%` })}
                  of={row.total}
                  segments={[
                    { value: row.download, series: 'download' },
                    { value: row.upload, series: 'upload' }
                  ]}
                />
                <span class="text-tabular">{percent}%</span>
              </span>
            </td>
          </tr>
        {/each}
      </tbody>
    </Table>
  {/if}
</Card>

<style>
  .filters-wrap {
    display: flex;
    flex-direction: column;
    gap: var(--space-sm);
  }

  .scope-chips {
    display: flex;
    flex-wrap: wrap;
    gap: 6px;
  }

  .filters {
    display: grid;
    grid-template-columns: repeat(auto-fill, minmax(180px, 220px));
    gap: var(--space-sm);
  }

  .key-bar {
    display: inline-block;
    width: 12px;
    height: 3px;
    border-radius: 2px;
  }

  .key-bar.rx {
    background: var(--color-chart-download);
  }

  .key-bar.tx {
    background: var(--color-chart-upload);
  }

  .key-bar.acc {
    background: var(--color-accent);
  }

  .placeholder {
    height: 260px;
  }

  .share {
    display: grid;
    grid-template-columns: minmax(120px, 1fr) 48px;
    gap: var(--space-sm);
    align-items: center;
    font-size: 12px;
    text-align: right;
  }
</style>
