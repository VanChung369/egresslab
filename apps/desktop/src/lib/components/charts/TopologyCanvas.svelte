<script lang="ts" module>
  import type { IconName } from '$lib/components/icons';

  export type CanvasHealth = 'ok' | 'warn' | 'crit' | 'idle';

  export type CanvasNode = {
    id: string;
    column: number;
    // In node pitches from the top; fractions are allowed.
    row: number;
    title: string;
    subtitle?: string;
    // The subtitle is a technical detail (an address, a generation), set in the code font.
    code?: boolean;
    status: string;
    icon: IconName;
    health: CanvasHealth;
    round?: boolean;
  };

  export type CanvasEdge = { from: string; to: string; health: CanvasHealth };
</script>

<script lang="ts">
  import Icon from '$lib/components/icons/Icon.svelte';

  let {
    columns,
    nodes,
    edges,
    selected = null,
    highlighted = null,
    label,
    legend = [],
    onselect
  }: {
    columns: readonly string[];
    nodes: readonly CanvasNode[];
    edges: readonly CanvasEdge[];
    selected?: string | null;
    highlighted?: ReadonlySet<string> | null;
    label: string;
    legend?: readonly { health: CanvasHealth; label: string }[];
    onselect: (id: string | null) => void;
  } = $props();

  const node = { width: 200, height: 52 };
  const gap = 60;
  const pitch = 68;
  const pad = 16;
  const head = 34;
  // Below this the canvas scrolls sideways rather than shrink its text further.
  const minScale = 0.8;

  let containerWidth = $state(0);

  const columnX = (index: number) => pad + index * (node.width + gap);
  const width = $derived(columnX(columns.length - 1) + node.width + pad);
  const height = $derived(head + pad + (Math.max(0, ...nodes.map((item) => item.row)) + 1) * pitch);
  const scale = $derived(
    containerWidth > 0 ? Math.max(minScale, Math.min(1, containerWidth / width)) : 1
  );

  const placed = $derived(
    new Map(nodes.map((item) => [item.id, { x: columnX(item.column), y: head + item.row * pitch }]))
  );

  const lit = (id: string) => !highlighted || highlighted.has(id);

  const curves = $derived(
    edges.flatMap((edge) => {
      const from = placed.get(edge.from);
      const to = placed.get(edge.to);
      if (!from || !to) return [];
      const x1 = from.x + node.width;
      const y1 = from.y + node.height / 2;
      const x2 = to.x;
      const y2 = to.y + node.height / 2;
      const bend = (x2 - x1) / 2;
      return [
        {
          ...edge,
          key: `${edge.from}>${edge.to}`,
          d: `M${x1},${y1} C${x1 + bend},${y1} ${x2 - bend},${y2} ${x2},${y2}`,
          middle: { x: (x1 + x2) / 2, y: (y1 + y2) / 2 },
          on: lit(edge.from) && lit(edge.to)
        }
      ];
    })
  );
</script>

<div class="canvas" bind:clientWidth={containerWidth} role="group" aria-label={label}>
  <div class="sizer" style:width="{width * scale}px" style:height="{height * scale}px">
    <div
      class="layer"
      style:width="{width}px"
      style:height="{height}px"
      style:transform="scale({scale})"
    >
      {#each columns as column, index (index)}
        <span
          class="column text-overline"
          style:left="{columnX(index)}px"
          style:width="{node.width}px">{column}</span
        >
      {/each}

      <svg {width} {height} aria-hidden="true">
        {#each curves as curve (curve.key)}
          <path
            class="edge {curve.health}"
            class:lit={highlighted && curve.on}
            class:dim={highlighted && !curve.on}
            d={curve.d}
          />
        {/each}
        {#each curves as curve (curve.key)}
          {#if curve.health === 'crit' && curve.on}
            <g class="cross" transform="translate({curve.middle.x} {curve.middle.y})">
              <circle r="8" />
              <path d="M-3,-3 L3,3 M3,-3 L-3,3" />
            </g>
          {/if}
        {/each}
      </svg>

      {#each nodes as item (item.id)}
        {@const at = placed.get(item.id)}
        {#if at}
          <button
            type="button"
            class="topology-node {item.health}"
            class:round={item.round}
            class:on={item.id === selected}
            class:dim={!lit(item.id)}
            style:left="{at.x}px"
            style:top="{at.y}px"
            style:width="{node.width}px"
            style:height="{node.height}px"
            aria-pressed={item.id === selected}
            title={item.status}
            onclick={() => onselect(item.id === selected ? null : item.id)}
          >
            <span class="icon"><Icon name={item.icon} size={15} /></span>
            <span class="text">
              <span class="title text-truncate">{item.title}</span>
              {#if item.subtitle}
                <span class="subtitle text-truncate" class:code={item.code}>{item.subtitle}</span>
              {/if}
            </span>
            <span class="dot" aria-hidden="true"></span>
            <span class="visually-hidden">{item.status}</span>
          </button>
        {/if}
      {/each}
    </div>
  </div>
</div>

{#if legend.length > 0}
  <ul class="legend">
    {#each legend as item (item.health)}
      <li>
        <svg width="22" height="8" aria-hidden="true">
          <path class="edge {item.health} lit" d="M1,4 L21,4" />
        </svg>
        {item.label}
      </li>
    {/each}
  </ul>
{/if}

<style>
  .canvas {
    overflow-x: auto;
    overflow-y: hidden;
  }

  .sizer {
    position: relative;
    margin: 0 auto;
  }

  .layer {
    position: absolute;
    top: 0;
    left: 0;
    transform-origin: 0 0;
  }

  svg {
    position: absolute;
    inset: 0;
    overflow: visible;
  }

  .column {
    position: absolute;
    top: 6px;
    text-align: left;
  }

  .edge {
    fill: none;
    stroke-width: 1.6;
    transition: opacity var(--duration-fast);
  }

  .edge.ok {
    stroke: var(--color-success);
    opacity: 0.6;
  }

  .edge.warn {
    stroke: var(--color-warning);
    opacity: 0.85;
  }

  .edge.crit {
    stroke: var(--color-critical);
    stroke-dasharray: 4 5;
  }

  .edge.idle {
    stroke: var(--color-border-strong);
    stroke-dasharray: 2 4;
  }

  .edge.lit {
    stroke-width: 2.6;
    opacity: 1;
  }

  .edge.dim {
    opacity: 0.18;
  }

  .legend {
    display: flex;
    flex-wrap: wrap;
    justify-content: flex-end;
    gap: 14px;
    margin: 0;
    padding: 0;
    list-style: none;
    color: var(--color-text-secondary);
    font-size: 11.5px;
  }

  .legend li {
    display: inline-flex;
    align-items: center;
    gap: 6px;
  }

  .legend svg {
    position: static;
  }

  .cross circle {
    fill: var(--color-surface);
    stroke: var(--color-critical);
    stroke-width: 1.5;
  }

  .cross path {
    stroke: var(--color-critical);
    stroke-width: 1.6;
    stroke-linecap: round;
  }

  .topology-node {
    position: absolute;
    display: flex;
    align-items: center;
    gap: 9px;
    padding: 0 12px 0 9px;
    border-radius: var(--radius-node);
    border: 1px solid var(--color-border-strong);
    background: var(--color-surface);
    color: var(--color-text);
    text-align: left;
    cursor: pointer;
    transition:
      border-color var(--duration-fast),
      box-shadow var(--duration-fast),
      opacity var(--duration-fast);
  }

  .topology-node:hover {
    border-color: var(--color-text-muted);
  }

  .topology-node.round {
    border-radius: 26px;
  }

  .topology-node.warn {
    border-color: var(--color-warning-border);
  }

  .topology-node.crit {
    border-color: var(--color-critical-border);
  }

  .topology-node.on {
    border-color: var(--color-accent);
    box-shadow: 0 0 0 3px var(--color-accent-background);
  }

  .topology-node.dim {
    opacity: 0.35;
  }

  .topology-node:focus-visible {
    box-shadow: var(--focus-ring);
  }

  .icon {
    display: grid;
    flex: none;
    place-items: center;
    width: 30px;
    height: 30px;
    border-radius: 8px;
    background: var(--color-neutral-background);
    color: var(--color-text-secondary);
  }

  .ok .icon {
    background: var(--color-success-background);
    color: var(--color-success);
  }

  .warn .icon {
    background: var(--color-warning-background);
    color: var(--color-warning);
  }

  .crit .icon {
    background: var(--color-critical-background);
    color: var(--color-critical);
  }

  .round .icon {
    border-radius: 50%;
  }

  .text {
    display: flex;
    flex: 1 1 auto;
    flex-direction: column;
    min-width: 0;
  }

  .title {
    font-size: 12.5px;
    font-weight: 600;
    line-height: 16px;
  }

  .subtitle {
    color: var(--color-text-muted);
    font-size: 11px;
    line-height: 14px;
  }

  .subtitle.code {
    font-family: var(--font-mono);
    font-size: 10.5px;
  }

  .dot {
    flex: none;
    width: 8px;
    height: 8px;
    border-radius: 50%;
    background: var(--color-text-muted);
  }

  .ok .dot {
    background: var(--color-success);
  }

  .warn .dot {
    background: var(--color-warning);
  }

  .crit .dot {
    background: var(--color-critical);
  }
</style>
