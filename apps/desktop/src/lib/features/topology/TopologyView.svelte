<script lang="ts">
  import { onMount } from 'svelte';
  import { page } from '$app/state';
  import { replaceState } from '$app/navigation';
  import Button from '$lib/components/buttons/Button.svelte';
  import TopologyCanvas, { type CanvasNode } from '$lib/components/charts/TopologyCanvas.svelte';
  import Card from '$lib/components/data/Card.svelte';
  import KeyValueList from '$lib/components/data/KeyValueList.svelte';
  import EmptyState from '$lib/components/feedback/EmptyState.svelte';
  import ErrorBanner from '$lib/components/feedback/ErrorBanner.svelte';
  import Loading from '$lib/components/feedback/Loading.svelte';
  import type { IconName } from '$lib/components/icons';
  import Icon from '$lib/components/icons/Icon.svelte';
  import Chip from '$lib/components/inputs/Chip.svelte';
  import SegmentedControl from '$lib/components/inputs/SegmentedControl.svelte';
  import { layerOpen } from '$lib/components/overlays/layers';
  import Badge from '$lib/components/status/Badge.svelte';
  import StatusDot from '$lib/components/status/StatusDot.svelte';
  import { apiConfig } from '$lib/api/config';
  import PageHeader from '$lib/features/PageHeader.svelte';
  import RoutesFreshness from '$lib/features/RoutesFreshness.svelte';
  import { healthTone } from '$lib/features/observability';
  import { codeText, shortId } from '$lib/features/presentation';
  import { t } from '$lib/i18n/index.svelte';
  import { routesReadFresh } from '$lib/state/freshness';
  import { topology } from '$lib/state/observability.svelte';
  import { startPolling } from '$lib/state/polling';
  import { routeTransport } from '$lib/types/profile';
  import { healths, nodeKind, type NodeKind, type TopologyNode } from '$lib/types/topology';
  import {
    buildGraph,
    columnKinds,
    issueNodes,
    layout,
    pathOf,
    pathSummary,
    stateText,
    subgraph
  } from './graph';

  type Filter = 'all' | 'issues';

  const kindIcon: Record<NodeKind, IconName> = {
    [nodeKind.endpoint]: 'shuffle',
    [nodeKind.profile]: 'route',
    [nodeKind.runtime]: 'server',
    [nodeKind.entryHop]: 'lock',
    [nodeKind.tunnel]: 'lock',
    [nodeKind.exitIp]: 'globe'
  };

  const read = topology.state;

  let filter = $state<Filter>('all');
  let selectedId = $state<string | null>(null);
  let focusMode = $state(false);
  let fullscreen = $state(false);
  let handledUrl: URL | undefined;

  onMount(() => startPolling(topology.refresh, apiConfig.snapshotPollMs));

  const fresh = $derived(routesReadFresh(read.view));
  const graph = $derived(read.view ? buildGraph(read.view, fresh) : null);
  $effect(() => {
    const url = page.url;
    if (url === handledUrl) return;
    const profileId = url.searchParams.get('profile');
    if (!profileId) return;
    const node = graph?.nodes.find(
      (item) => item.kind === nodeKind.profile && item.profile_id === profileId
    );
    if (node) {
      handledUrl = url;
      filter = 'all';
      selectedId = node.id;
      replaceState('/topology', page.state);
    }
  });
  const issues = $derived(graph ? issueNodes(graph) : new Set<string>());
  const shownGraph = $derived(graph && filter === 'issues' ? subgraph(graph, issues) : graph);
  const selected = $derived(
    selectedId && shownGraph ? (shownGraph.byId.get(selectedId) ?? null) : null
  );
  const path = $derived(selected && shownGraph ? pathOf(shownGraph, selected.id) : null);
  const summary = $derived(graph ? pathSummary(graph) : null);

  const filterOptions = $derived([
    { value: 'all' as Filter, label: t('topology.filter.all') },
    { value: 'issues' as Filter, label: t('topology.filter.issues') }
  ]);
  const columns = $derived(columnKinds(shownGraph).map((kind) => t(`topology.column.${kind}`)));
  const legend = $derived(
    healths.map((value) => ({ health: value, label: t(`observe.health.${value}`) }))
  );

  const title = (node: TopologyNode) =>
    node.hop_role ? t(`profiles.hop.${node.hop_role}`) : node.label || shortId(node.id);

  function detailsLink(node: TopologyNode): string | undefined {
    if (node.kind === nodeKind.endpoint && node.endpoint_id) {
      return `/endpoints?endpoint=${encodeURIComponent(node.endpoint_id)}`;
    }
    if (node.kind === nodeKind.exitIp && node.reservation_id) {
      return `/ip-intelligence?reservation=${encodeURIComponent(node.reservation_id)}`;
    }
    if (node.profile_id) {
      const view =
        node.kind === nodeKind.tunnel || node.kind === nodeKind.entryHop ? 'tunnels' : 'profiles';
      return `/${view}?profile=${encodeURIComponent(node.profile_id)}`;
    }
    if (node.kind === nodeKind.runtime) return '/runtimes';
  }

  const canvasNodes = $derived<CanvasNode[]>(
    shownGraph
      ? layout(shownGraph).map((node) => ({
          id: node.id,
          column: node.column,
          row: node.row,
          title: title(node),
          subtitle: node.hop_role ? node.label : node.detail || stateText(node),
          code: Boolean(node.hop_role || node.detail),
          status: `${t(`topology.kind.${node.kind}`)} · ${stateText(node)} · ${t(`observe.health.${node.health}`)}`,
          icon: kindIcon[node.kind],
          health: node.health,
          kind: node.kind,
          round: node.kind === nodeKind.exitIp
        }))
      : []
  );

  const details = $derived.by(() => {
    if (!selected) return [];
    const ids: [string | undefined, string][] = [
      [selected.profile_id, t('topology.profileId')],
      [selected.runtime_id, t('topology.runtimeId')],
      [selected.endpoint_id, t('topology.endpointId')],
      [selected.reservation_id, t('topology.reservationId')]
    ];
    return [
      { label: t('topology.kind'), value: t(`topology.kind.${selected.kind}`) },
      {
        label: t('topology.name'),
        value: selected.label || shortId(selected.id),
        mono: selected.kind !== nodeKind.profile
      },
      ...(selected.detail
        ? [{ label: t('topology.detail'), value: selected.detail, mono: true }]
        : []),
      { label: t('topology.state'), value: stateText(selected) },
      ...(selected.error_code
        ? [{ label: t('topology.error'), value: codeText(selected.error_code) }]
        : []),
      ...ids.flatMap(([value, label]) => (value ? [{ label, value, mono: true }] : [])),
      ...(selected.kind === nodeKind.tunnel || selected.kind === nodeKind.entryHop
        ? [
            {
              label: t('profiles.transport'),
              value: t(`profiles.transport.${routeTransport.direct}`)
            }
          ]
        : [])
    ];
  });

  const pathNodes = $derived(
    path && shownGraph && selected
      ? layout(shownGraph)
          .filter((node) => path.has(node.id) && node.id !== selected.id)
          .sort((a, b) => a.column - b.column || a.row - b.row)
      : []
  );

  function onkeydown(event: KeyboardEvent): void {
    if (event.key === 'Escape' && !event.defaultPrevented && !layerOpen()) {
      if (selectedId) selectedId = null;
      else if (fullscreen) fullscreen = false;
    }
  }
</script>

<svelte:window {onkeydown} />

<PageHeader title={t('topology.title')} description={t('topology.description')}>
  {#snippet actions()}
    <Button icon="refresh" onclick={() => void topology.refresh()}>{t('common.refresh')}</Button>
    <Button icon="fit-view" onclick={() => (fullscreen = !fullscreen)}>
      {fullscreen ? t('topology.exitFullscreen') : t('topology.fullscreen')}
    </Button>
  {/snippet}
</PageHeader>

{#if read.error}
  <ErrorBanner error={read.error} title={t('topology.loadFailed')} />
{:else}
  <RoutesFreshness view={read.view} />
{/if}

{#if !read.loaded}
  <Card>
    <Loading label={t('topology.loading')} />
  </Card>
{:else if !graph}
  <!-- Not read: the error banner says so, and nothing is claimed empty. -->
{:else if graph.nodes.length === 0}
  <Card>
    <EmptyState icon="network" title={t('topology.empty')} description={t('topology.emptyBody')} />
  </Card>
{:else}
  <div class="topo-wrap" class:fullscreen>
    {#snippet inspectorPanel()}
      {#if selected}
        <div class="panel-head">
          <div class="panel-title">
            <span class="text-overline">{t(`topology.kind.${selected.kind}`)}</span>
            <strong class="text-truncate">{title(selected)}</strong>
          </div>
          <Button
            size="xs"
            variant="ghost"
            icon="close"
            label={t('topology.clear')}
            onclick={() => (selectedId = null)}
          />
        </div>
        <div class="panel-body">
          <div>
            <Badge tone={healthTone[selected.health]}>
              {t(`observe.health.${selected.health}`)}
            </Badge>
          </div>
          <KeyValueList items={details} />
          {#if pathNodes.length > 0}
            <section class="block">
              <h3 class="text-overline">{t('topology.path')}</h3>
              <ul class="path">
                {#each pathNodes as node (node.id)}
                  <li>
                    <button type="button" class="path-node" onclick={() => (selectedId = node.id)}>
                      <Icon name={kindIcon[node.kind]} size={14} />
                      <span class="text-truncate">{title(node)}</span>
                      <span class="text-caption">{stateText(node)}</span>
                    </button>
                  </li>
                {/each}
              </ul>
            </section>
          {/if}
        </div>
        {#if detailsLink(selected)}
          <div class="panel-foot">
            <a class="details-link" href={detailsLink(selected)}>
              <Icon name="external-link" size={14} />
              {t('topology.openResource')}
            </a>
          </div>
        {/if}
      {/if}
    {/snippet}

    {#snippet emptyState()}
      <EmptyState icon="check-circle" title={t('topology.noIssues')}>
        {#snippet actions()}
          <Button onclick={() => (filter = 'all')}>{t('topology.filter.all')}</Button>
        {/snippet}
      </EmptyState>
    {/snippet}

    <TopologyCanvas
      {columns}
      nodes={canvasNodes}
      edges={shownGraph?.edges ?? []}
      selected={selected?.id ?? null}
      highlighted={path}
      focusMode={focusMode && Boolean(selected)}
      label={t('topology.canvas')}
      {legend}
      sidePanel={selected ? inspectorPanel : undefined}
      empty={emptyState}
      onselect={(id) => (selectedId = id)}
    >
      {#snippet topBar()}
        <SegmentedControl
          bind:value={filter}
          options={filterOptions}
          label={t('topology.filter.label')}
        />
        <Chip selected={focusMode} disabled={!selected} onclick={() => (focusMode = !focusMode)}>
          {t('topology.focus')}
        </Chip>
        {#if summary}
          <span class="bar-div"></span>
          <span class="sum-counts">
            <span class="sum-chip"><StatusDot tone="success" />{summary.ok}</span>
            <span class="sum-chip"><StatusDot tone="warning" />{summary.warn}</span>
            <span class="sum-chip"><StatusDot tone="critical" />{summary.crit}</span>
            <span class="sum-chip"><StatusDot tone="neutral" />{summary.idle}</span>
          </span>
        {/if}
      {/snippet}
    </TopologyCanvas>
  </div>
{/if}

<style>
  .topo-wrap {
    height: calc(100vh - 234px);
    min-height: 480px;
  }

  .topo-wrap.fullscreen {
    position: fixed;
    inset: 0;
    z-index: var(--layer-drawer);
    height: auto;
    padding: 12px;
    background: var(--color-background);
  }

  .bar-div {
    width: 1px;
    height: 18px;
    background: var(--color-border);
  }

  .sum-counts {
    display: inline-flex;
    align-items: center;
    gap: 10px;
    padding: 0 6px;
    font-family: var(--font-mono);
    font-size: 12px;
  }

  .sum-chip {
    display: inline-flex;
    align-items: center;
    gap: 5px;
    color: var(--color-text-secondary);
  }

  .panel-head {
    display: flex;
    align-items: flex-start;
    justify-content: space-between;
    gap: 10px;
    padding: 14px 16px;
    border-bottom: 1px solid var(--color-border);
  }

  .panel-title {
    display: flex;
    flex-direction: column;
    gap: 2px;
    min-width: 0;
  }

  .panel-body {
    flex: 1 1 auto;
    overflow: auto;
    padding: 14px 16px;
    display: flex;
    flex-direction: column;
    gap: 14px;
  }

  .panel-foot {
    padding: 10px 16px;
    border-top: 1px solid var(--color-border);
  }

  .details-link {
    display: inline-flex;
    align-items: center;
    gap: 6px;
    font-size: 13px;
    color: var(--color-accent);
  }

  .block {
    display: flex;
    flex-direction: column;
    gap: 8px;
    min-width: 0;
  }

  .path {
    display: flex;
    flex-direction: column;
    gap: 2px;
    margin: 0;
    padding: 0;
    list-style: none;
  }

  .path-node {
    display: grid;
    grid-template-columns: 14px minmax(0, 1fr) auto;
    gap: var(--space-sm);
    align-items: center;
    width: 100%;
    padding: 6px 8px;
    border: 0;
    border-radius: var(--radius-control);
    background: transparent;
    color: var(--color-text);
    font-size: 13px;
    text-align: left;
    cursor: pointer;
  }

  .path-node:hover {
    background: var(--color-hover);
  }
</style>
