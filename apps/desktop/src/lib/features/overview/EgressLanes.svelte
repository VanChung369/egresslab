<script lang="ts">
  import Icon from '$lib/components/icons/Icon.svelte';
  import StatusDot from '$lib/components/status/StatusDot.svelte';
  import { healthTone, worstHealth } from '$lib/features/observability';
  import { stateText, type Graph } from '$lib/features/topology/graph';
  import { t } from '$lib/i18n/index.svelte';
  import { health, nodeKind, type Health, type TopologyNode } from '$lib/types/topology';

  let { graph }: { graph: Graph } = $props();

  const shownLanes = 6;
  const shownEndpoints = 3;

  type Cell = {
    title: string;
    subtitle?: string;
    health: Health;
    placeholder?: boolean;
    href?: string;
  };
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
          placeholder: !tunnel,
          href: id && tunnel ? `/tunnels?profile=${encodeURIComponent(id)}` : undefined
        }
      : { title: t('overview.routes.notBound'), health: health.idle, placeholder: true };

    return {
      id: profile.id,
      endpoints,
      links: [toEndpoints, toTunnel, toExit],
      profile: {
        title: profile.label,
        subtitle: stateText(profile),
        health: profile.health,
        href: id ? `/profiles?profile=${encodeURIComponent(id)}` : undefined
      },
      tunnel: tunnelCell,
      exit: exit
        ? {
            title: exit.label || t('overview.routes.noIp'),
            subtitle: stateText(exit),
            health: exit.health,
            placeholder: !exit.label,
            href: exit.reservation_id
              ? `/ip-intelligence?reservation=${encodeURIComponent(exit.reservation_id)}`
              : undefined
          }
        : { title: t('overview.routes.noIp'), health: health.idle, placeholder: true }
    };
  }

  const lanes = $derived(
    graph.nodes.filter((node) => node.kind === nodeKind.profile).map((node) => lane(node))
  );
</script>

{#snippet cell(item: Cell)}
  {#if item.href}
    <a href={item.href} class="lane-cell" class:placeholder={item.placeholder}>
      {@render cellContents(item)}
    </a>
  {:else}
    <div class="lane-cell" class:placeholder={item.placeholder}>
      {@render cellContents(item)}
    </div>
  {/if}
{/snippet}

{#snippet cellContents(item: Cell)}
  <span class="node-text">
    <span class="node-title text-truncate" title={item.title}>{item.title}</span>
    {#if item.subtitle}
      <span class="text-caption text-truncate" title={item.subtitle}>{item.subtitle}</span>
    {/if}
  </span>
  <span class="cell-dot">
    <StatusDot tone={healthTone[item.health]} />
  </span>
{/snippet}

{#snippet link(value: Health)}
  <span
    class="lane-link {value}"
    role="img"
    aria-label={t('overview.routes.link', { health: t(`observe.health.${value}`) })}
  >
    {#if value === 'crit'}
      <span class="lane-x" aria-hidden="true"><Icon name="close" size={10} /></span>
    {/if}
  </span>
{/snippet}

{#if lanes.length === 0}
  <p class="text-secondary empty">{t('overview.routes.empty')}</p>
{:else}
  <div class="lanes-scroll">
    <div class="lanes">
      <div class="lane-head text-overline">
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
                <a
                  class="endpoint"
                  href={`/endpoints?endpoint=${encodeURIComponent(endpoint.endpoint_id ?? '')}`}
                >
                  <StatusDot tone={healthTone[endpoint.health]} />
                  <span class="text-truncate" title={endpoint.detail ?? endpoint.label}
                    >{endpoint.label}</span
                  >
                  <span class="visually-hidden">{stateText(endpoint)}</span>
                </a>
              {:else}
                <span class="endpoint placeholder">{t('overview.routes.noEndpoint')}</span>
              {/each}
              {#if item.endpoints.length > shownEndpoints}
                <span class="text-caption">
                  {t('overview.routes.more', { count: item.endpoints.length - shownEndpoints })}
                </span>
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
        <p class="text-caption more-lanes">
          {t('overview.routes.more', { count: lanes.length - shownLanes })}
        </p>
      {/if}
    </div>
  </div>
{/if}

<style>
  .lanes-scroll {
    overflow-x: auto;
  }

  .lanes {
    --lane-columns: minmax(160px, 1fr) 28px minmax(160px, 1fr) 28px minmax(160px, 1fr) 28px
      minmax(160px, 1fr);
    display: flex;
    flex-direction: column;
    min-width: 760px;
    padding-bottom: 6px;
  }

  .lane-head {
    display: grid;
    grid-template-columns: var(--lane-columns);
    align-items: center;
    padding: 12px 16px 8px;
  }

  ul {
    display: flex;
    flex-direction: column;
    margin: 0;
    padding: 0;
    list-style: none;
  }

  .lane {
    display: grid;
    grid-template-columns: var(--lane-columns);
    align-items: stretch;
    padding: 8px 16px;
    border-top: 1px solid var(--color-border);
  }

  .lane:hover {
    background: var(--color-hover);
  }

  .endpoints {
    display: flex;
    flex-direction: column;
    gap: 4px;
    min-width: 0;
    min-height: 54px;
    justify-content: center;
    padding: 8px 10px;
    border: 1px solid var(--color-border);
    border-radius: 8px;
    background: var(--color-surface-raised);
  }

  .endpoint {
    display: flex;
    align-items: center;
    gap: 8px;
    min-width: 0;
    font-size: 13px;
    color: inherit;
    text-decoration: none;
  }

  .endpoint:hover {
    color: var(--color-accent);
  }

  .lane-cell {
    display: flex;
    align-items: center;
    gap: 8px;
    min-width: 0;
    min-height: 54px;
    padding: 8px 10px;
    border: 1px solid var(--color-border);
    border-radius: 8px;
    background: var(--color-surface-raised);
    color: var(--color-text);
    text-decoration: none;
  }

  a.lane-cell:hover {
    border-color: var(--color-border-strong);
    text-decoration: none;
  }

  .node-text {
    display: flex;
    flex: 1 1 auto;
    flex-direction: column;
    min-width: 0;
  }

  .node-title {
    font-size: 13px;
    font-weight: 500;
  }

  .cell-dot {
    flex: none;
    margin-left: auto;
  }

  .placeholder,
  .placeholder .node-title {
    color: var(--color-text-muted);
    font-weight: 400;
  }

  .lane-cell.placeholder {
    border-style: dashed;
  }

  .lane-link {
    position: relative;
    align-self: center;
    height: 2px;
    background: var(--color-border-strong);
  }

  .lane-link::after {
    content: '';
    position: absolute;
    right: -1px;
    top: -3px;
    border: 4px solid transparent;
    border-left: 5px solid var(--color-border-strong);
    border-right: 0;
  }

  .lane-link.ok {
    background: var(--color-success);
    opacity: 0.7;
  }

  .lane-link.ok::after {
    border-left-color: var(--color-success);
  }

  .lane-link.warn {
    background: var(--color-warning);
  }

  .lane-link.warn::after {
    border-left-color: var(--color-warning);
  }

  .lane-link.crit {
    background: repeating-linear-gradient(
      to right,
      var(--color-critical) 0 4px,
      transparent 4px 7px
    );
  }

  .lane-link.crit::after {
    border-left-color: var(--color-critical);
  }

  .lane-x {
    position: absolute;
    left: 50%;
    top: 50%;
    width: 16px;
    height: 16px;
    margin: -8px 0 0 -8px;
    border-radius: 50%;
    background: var(--color-surface);
    border: 1px solid var(--color-critical);
    color: var(--color-critical);
    display: grid;
    place-items: center;
    z-index: 1;
  }

  .empty {
    margin: 0;
    padding: 16px;
    font-size: 13px;
  }

  .more-lanes {
    padding: 8px 16px 0;
  }
</style>
