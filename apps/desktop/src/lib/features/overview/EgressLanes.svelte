<script lang="ts">
  import StatusDot from '$lib/components/status/StatusDot.svelte';
  import { healthTone, worstHealth } from '$lib/features/observability';
  import { stateText, type Graph } from '$lib/features/topology/graph';
  import { t } from '$lib/i18n/index.svelte';
  import { health, nodeKind, type Health, type TopologyNode } from '$lib/types/topology';

  let { graph }: { graph: Graph } = $props();

  const shownLanes = 6;
  const shownEndpoints = 3;

  type Cell = { title: string; subtitle?: string; health: Health; placeholder?: boolean };
  type Lane = {
    id: string;
    endpoints: TopologyNode[];
    links: [Health, Health, Health];
    profile: Cell;
    tunnel: Cell;
    exit: Cell;
  };

  const edgeHealth = (from: string | undefined, to: string | undefined) =>
    graph.edges.find((edge) => edge.from === from && edge.to === to)?.health;

  function lane(profile: TopologyNode): Lane {
    const id = profile.profile_id;
    const endpoints = graph.nodes.filter(
      (node) => node.kind === nodeKind.endpoint && node.profile_id === id
    );
    const runtime = (graph.down.get(profile.id) ?? [])
      .map((next) => graph.byId.get(next))
      .find((node) => node?.kind === nodeKind.runtime);
    const tunnel = graph.byId.get(`tunnel:${id}`);
    const exit = graph.nodes.find(
      (node) => node.kind === nodeKind.exitIp && node.profile_id === id
    );

    const toEndpoints = worstHealth(
      endpoints.map((node) => edgeHealth(node.id, profile.id) ?? health.idle)
    );
    const toTunnel = worstHealth(
      [edgeHealth(profile.id, runtime?.id), edgeHealth(runtime?.id, tunnel?.id)].filter(
        (value): value is Health => value !== undefined
      )
    );
    const toExit = exit
      ? (edgeHealth((tunnel ?? runtime)?.id, exit.id) ?? health.idle)
      : health.idle;

    // The tunnel's cell also carries its runtime: its dot and state are the worse of the two.
    const host = [tunnel, runtime]
      .filter((node): node is TopologyNode => node !== undefined)
      .reduce<TopologyNode | undefined>(
        (worst, node) =>
          worst && worstHealth([worst.health, node.health]) === worst.health ? worst : node,
        undefined
      );
    const tunnelCell: Cell = host
      ? {
          title: tunnel?.label || t('overview.routes.noTunnel'),
          subtitle: [runtime?.label, stateText(host)].filter(Boolean).join(' · '),
          health: host.health,
          placeholder: !tunnel
        }
      : { title: t('overview.routes.notBound'), health: health.idle, placeholder: true };

    return {
      id: profile.id,
      endpoints,
      links: [toEndpoints, toTunnel, toExit],
      profile: { title: profile.label, subtitle: stateText(profile), health: profile.health },
      tunnel: tunnelCell,
      exit: exit
        ? {
            title: exit.label || t('overview.routes.noIp'),
            subtitle: stateText(exit),
            health: exit.health,
            placeholder: !exit.label
          }
        : { title: t('overview.routes.noIp'), health: health.idle, placeholder: true }
    };
  }

  const lanes = $derived(
    graph.nodes.filter((node) => node.kind === nodeKind.profile).map((node) => lane(node))
  );
</script>

{#snippet cell(item: Cell)}
  <div class="node" class:placeholder={item.placeholder}>
    <StatusDot tone={healthTone[item.health]} />
    <span class="node-text">
      <span class="node-title text-truncate" title={item.title}>{item.title}</span>
      {#if item.subtitle}
        <span class="text-caption text-truncate" title={item.subtitle}>{item.subtitle}</span>
      {/if}
    </span>
  </div>
{/snippet}

{#snippet link(value: Health)}
  <span
    class="link {value}"
    role="img"
    aria-label={t('overview.routes.link', { health: t(`observe.health.${value}`) })}
  ></span>
{/snippet}

{#if lanes.length === 0}
  <p class="text-secondary empty">{t('overview.routes.empty')}</p>
{:else}
  <div class="lanes">
    <div class="head text-label">
      <span>{t('overview.routes.endpoints')}</span>
      <span></span>
      <span>{t('overview.routes.profile')}</span>
      <span></span>
      <span>{t('overview.routes.tunnel')}</span>
      <span></span>
      <span>{t('overview.routes.exit')}</span>
    </div>
    <ul>
      {#each lanes.slice(0, shownLanes) as item (item.id)}
        <li class="lane">
          <div class="endpoints">
            {#each item.endpoints.slice(0, shownEndpoints) as endpoint (endpoint.id)}
              <span class="endpoint">
                <StatusDot tone={healthTone[endpoint.health]} />
                <span class="text-truncate" title={endpoint.detail ?? endpoint.label}
                  >{endpoint.label}</span
                >
                <span class="visually-hidden">{stateText(endpoint)}</span>
              </span>
            {:else}
              <span class="endpoint placeholder">{t('overview.routes.noEndpoint')}</span>
            {/each}
            {#if item.endpoints.length > shownEndpoints}
              <span class="text-caption"
                >{t('overview.routes.more', {
                  count: item.endpoints.length - shownEndpoints
                })}</span
              >
            {/if}
          </div>
          {@render link(item.links[0])}
          {@render cell(item.profile)}
          {@render link(item.links[1])}
          {@render cell(item.tunnel)}
          {@render link(item.links[2])}
          {@render cell(item.exit)}
        </li>
      {/each}
    </ul>
    {#if lanes.length > shownLanes}
      <p class="text-caption">{t('overview.routes.more', { count: lanes.length - shownLanes })}</p>
    {/if}
  </div>
{/if}

<style>
  .lanes {
    --lane-columns: minmax(0, 1.15fr) 40px minmax(0, 1fr) 40px minmax(0, 1fr) 40px minmax(0, 0.9fr);
    display: flex;
    flex-direction: column;
    gap: var(--space-sm);
    overflow-x: auto;
  }

  .head,
  .lane {
    display: grid;
    grid-template-columns: var(--lane-columns);
    min-width: 720px;
  }

  .head {
    color: var(--color-text-muted);
  }

  ul {
    display: flex;
    flex-direction: column;
    gap: var(--space-sm);
    margin: 0;
    padding: 0;
    list-style: none;
  }

  .lane {
    align-items: center;
  }

  .endpoints {
    display: flex;
    flex-direction: column;
    gap: 4px;
    min-width: 0;
    padding: 6px 10px;
    border: 1px solid var(--color-border);
    border-radius: 8px;
    background: var(--color-surface-sunken);
  }

  .endpoint {
    display: flex;
    align-items: center;
    gap: 8px;
    min-width: 0;
    font-size: 13px;
  }

  .node {
    display: flex;
    align-items: center;
    gap: 10px;
    min-width: 0;
    min-height: 44px;
    padding: 6px 10px;
    border: 1px solid var(--color-border);
    border-radius: 8px;
    background: var(--color-surface-sunken);
  }

  .node-text {
    display: flex;
    flex-direction: column;
    min-width: 0;
  }

  .node-title {
    font-size: 13px;
    font-weight: 500;
  }

  .placeholder,
  .placeholder .node-title {
    color: var(--color-text-muted);
    font-weight: 400;
  }

  .node.placeholder {
    border-style: dashed;
  }

  .link {
    height: 0;
    margin: 0 4px;
    border-top: 2px solid var(--color-border-strong);
  }

  .link.ok {
    border-top-color: var(--color-success);
  }

  .link.warn {
    border-top-color: var(--color-warning);
  }

  .link.crit {
    border-top-style: dashed;
    border-top-color: var(--color-critical);
  }

  .link.idle {
    border-top-style: dotted;
  }

  .empty {
    margin: 0;
    font-size: 13px;
  }
</style>
