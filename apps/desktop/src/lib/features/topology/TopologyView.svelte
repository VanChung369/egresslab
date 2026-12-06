<script lang="ts">
  import { onMount } from 'svelte';
  import Button from '$lib/components/buttons/Button.svelte';
  import TopologyCanvas, { type CanvasNode } from '$lib/components/charts/TopologyCanvas.svelte';
  import Card from '$lib/components/data/Card.svelte';
  import KeyValueList from '$lib/components/data/KeyValueList.svelte';
  import EmptyState from '$lib/components/feedback/EmptyState.svelte';
  import ErrorBanner from '$lib/components/feedback/ErrorBanner.svelte';
  import Loading from '$lib/components/feedback/Loading.svelte';
  import type { IconName } from '$lib/components/icons';
  import Icon from '$lib/components/icons/Icon.svelte';
  import SegmentedControl from '$lib/components/inputs/SegmentedControl.svelte';
  import Badge from '$lib/components/status/Badge.svelte';
  import { apiConfig } from '$lib/api/config';
  import PageHeader from '$lib/features/PageHeader.svelte';
  import RoutesFreshness from '$lib/features/RoutesFreshness.svelte';
  import { healthTone } from '$lib/features/observability';
  import { codeText, shortId } from '$lib/features/presentation';
  import { t } from '$lib/i18n/index.svelte';
  import { routesReadFresh } from '$lib/state/freshness';
  import { topology } from '$lib/state/observability.svelte';
  import { startPolling } from '$lib/state/polling';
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

  onMount(() => startPolling(topology.refresh, apiConfig.snapshotPollMs));

  const fresh = $derived(routesReadFresh(read.view));
  const graph = $derived(read.view ? buildGraph(read.view, fresh) : null);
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
      ...ids.flatMap(([value, label]) => (value ? [{ label, value, mono: true }] : []))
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
    if (event.key === 'Escape' && selectedId) selectedId = null;
  }
</script>

<svelte:window {onkeydown} />

<PageHeader title={t('topology.title')} description={t('topology.description')}>
  {#snippet actions()}
    <Button icon="refresh" onclick={() => void topology.refresh()}>{t('common.refresh')}</Button>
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
  <div class="wrap">
    <Card>
      {#snippet header()}
        <SegmentedControl
          bind:value={filter}
          options={filterOptions}
          label={t('topology.filter.label')}
        />
        {#if summary}
          <span class="summary text-secondary">
            {t('topology.summary', {
              total: summary.total,
              ok: summary.ok,
              warn: summary.warn,
              crit: summary.crit,
              idle: summary.idle
            })}
          </span>
        {/if}
      {/snippet}
      {#if canvasNodes.length === 0}
        <EmptyState icon="check-circle" title={t('topology.noIssues')} />
      {:else}
        <TopologyCanvas
          {columns}
          nodes={canvasNodes}
          edges={shownGraph?.edges ?? []}
          selected={selected?.id ?? null}
          highlighted={path}
          label={t('topology.canvas')}
          {legend}
          onselect={(id) => (selectedId = id)}
        />
      {/if}
    </Card>

    <Card title={t('topology.details')}>
      {#snippet actions()}
        {#if selected}
          <Button
            size="xs"
            variant="ghost"
            icon="close"
            label={t('topology.clear')}
            onclick={() => (selectedId = null)}
          />
        {/if}
      {/snippet}
      {#if !selected}
        <p class="text-secondary hint">{t('topology.select')}</p>
      {:else}
        <div class="side">
          <section class="block">
            <span>
              <Badge tone={healthTone[selected.health]}>
                {t(`observe.health.${selected.health}`)}
              </Badge>
            </span>
            <KeyValueList items={details} />
          </section>
          {#if pathNodes.length > 0}
            <section class="block">
              <h3 class="text-overline">{t('topology.path')}</h3>
              <ul class="path">
                {#each pathNodes as node (node.id)}
                  <li>
                    <button type="button" class="path-node" onclick={() => (selectedId = node.id)}>
                      <Icon name={kindIcon[node.kind]} size={14} />
                      <span class="text-truncate">{title(node)}</span>
                      <span class="state text-caption">{stateText(node)}</span>
                    </button>
                  </li>
                {/each}
              </ul>
            </section>
          {/if}
        </div>
      {/if}
    </Card>
  </div>
{/if}

<style>
  .wrap {
    display: grid;
    grid-template-columns: minmax(0, 1fr);
    gap: var(--space-lg);
    align-items: start;
  }

  .summary {
    margin-left: auto;
    font-size: 12px;
    font-variant-numeric: tabular-nums;
  }

  .hint {
    font-size: 13px;
  }

  .side {
    display: grid;
    grid-template-columns: repeat(auto-fit, minmax(260px, 1fr));
    gap: var(--space-lg) var(--space-2xl);
    align-items: start;
  }

  .block {
    display: flex;
    flex-direction: column;
    gap: var(--space-md);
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

  @media (min-width: 1680px) {
    .wrap {
      grid-template-columns: minmax(0, 1fr) 300px;
    }
  }
</style>
