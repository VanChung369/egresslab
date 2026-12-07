<script lang="ts" module>
  import type { IconName } from '$lib/components/icons';

  export type CanvasHealth = 'ok' | 'warn' | 'crit' | 'idle';
  export type CanvasNodeKind =
    'endpoint' | 'profile' | 'runtime' | 'entry_hop' | 'tunnel' | 'exit_ip';

  export type CanvasNode = {
    id: string;
    column: number;
    row: number;
    title: string;
    subtitle?: string;
    code?: boolean;
    status: string;
    icon: IconName;
    health: CanvasHealth;
    kind?: CanvasNodeKind;
    round?: boolean;
  };

  export type CanvasEdge = { from: string; to: string; health: CanvasHealth };
</script>

<script lang="ts">
  import type { Snippet } from 'svelte';
  import Icon from '$lib/components/icons/Icon.svelte';
  import { t } from '$lib/i18n/index.svelte';
  import { preferences } from '$lib/state/preferences.svelte';

  let {
    columns,
    nodes,
    edges,
    selected = null,
    highlighted = null,
    focusMode = false,
    label,
    legend = [],
    topBar,
    sidePanel,
    empty,
    onselect
  }: {
    columns: readonly string[];
    nodes: readonly CanvasNode[];
    edges: readonly CanvasEdge[];
    selected?: string | null;
    highlighted?: ReadonlySet<string> | null;
    focusMode?: boolean;
    label: string;
    legend?: readonly { health: CanvasHealth; label: string }[];
    topBar?: Snippet;
    sidePanel?: Snippet;
    empty?: Snippet;
    onselect: (id: string | null) => void;
  } = $props();

  const isEmpty = $derived(nodes.length === 0 && Boolean(empty));

  const prefs = preferences();
  const node = { width: 208, height: 52 };
  const gap = 64;
  const pitch = 68;
  const pad = 28;
  const head = 44;

  let container = $state<HTMLDivElement>();
  let containerWidth = $state(0);
  let containerHeight = $state(0);

  let zoom = $state(1);
  let panX = $state(0);
  let panY = $state(0);
  let initialized = false;
  let dragging = $state<{ x: number; y: number; ox: number; oy: number; moved: boolean } | null>(
    null
  );

  const columnX = (index: number) => pad + index * (node.width + gap);
  const width = $derived(columnX(Math.max(0, columns.length - 1)) + node.width + pad);
  const height = $derived(head + pad + (Math.max(0, ...nodes.map((item) => item.row)) + 1) * pitch);

  function fit(): void {
    if (!containerWidth || !containerHeight) return;
    const panelW = sidePanel ? 346 : 0;
    const topPad = topBar ? 56 : 16;
    const aw = Math.max(220, containerWidth - panelW - 24);
    const ah = Math.max(180, containerHeight - topPad - 56);
    const k = Math.max(0.45, Math.min(1.15, aw / width, ah / height));
    zoom = k;
    panX = 12 + (aw - width * k) / 2;
    panY = topPad + (ah - height * k) / 2;
  }

  $effect(() => {
    if (containerWidth > 0 && containerHeight > 0 && !initialized && nodes.length > 0) {
      initialized = true;
      fit();
    }
  });

  function zoomAt(factor: number, cx = containerWidth / 2, cy = containerHeight / 2): void {
    const next = Math.max(0.35, Math.min(2.2, zoom * factor));
    const ratio = next / zoom;
    panX = cx - (cx - panX) * ratio;
    panY = cy - (cy - panY) * ratio;
    zoom = next;
  }

  function handlePointerDown(event: PointerEvent): void {
    if (isEmpty || event.button !== 0) return;
    const target = event.target as HTMLElement | null;
    if (
      target?.closest(
        '.topology-node, .topo-tools, .topo-legend, .topo-bar, .topo-panel, button, a'
      )
    )
      return;
    dragging = { x: event.clientX, y: event.clientY, ox: panX, oy: panY, moved: false };
    (event.currentTarget as HTMLElement).setPointerCapture(event.pointerId);
  }

  function handlePointerMove(event: PointerEvent): void {
    if (!dragging) return;
    const dx = event.clientX - dragging.x;
    const dy = event.clientY - dragging.y;
    if (Math.abs(dx) + Math.abs(dy) > 3) dragging.moved = true;
    panX = dragging.ox + dx;
    panY = dragging.oy + dy;
  }

  function handlePointerUp(): void {
    if (!dragging) return;
    const moved = dragging.moved;
    dragging = null;
    if (!moved && selected) onselect(null);
  }

  function handleWheel(event: WheelEvent): void {
    if (isEmpty || !container) return;
    event.preventDefault();
    const rect = container.getBoundingClientRect();
    zoomAt(event.deltaY < 0 ? 1.1 : 1 / 1.1, event.clientX - rect.left, event.clientY - rect.top);
  }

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

  const kindClass = (item: CanvasNode) => {
    if (item.kind === 'endpoint') return 'k-proxy';
    if (item.kind === 'profile') return 'k-profile';
    if (item.kind === 'tunnel' || item.kind === 'entry_hop') return 'k-tunnel';
    if (item.kind === 'exit_ip') return 'k-exit';
    return 'k-runtime';
  };
</script>

<!-- svelte-ignore a11y_no_noninteractive_element_interactions -->
<div
  class="topo"
  class:is-pan={Boolean(dragging)}
  class:is-empty={isEmpty}
  bind:this={container}
  bind:clientWidth={containerWidth}
  bind:clientHeight={containerHeight}
  role="application"
  aria-label={label}
  onpointerdown={handlePointerDown}
  onpointermove={handlePointerMove}
  onpointerup={handlePointerUp}
  onpointercancel={() => (dragging = null)}
  onlostpointercapture={() => (dragging = null)}
  onwheel={handleWheel}
>
  {#if !isEmpty}
    <div
      class="layer"
      style:width="{width}px"
      style:height="{height}px"
      style:transform="translate({panX}px, {panY}px) scale({zoom})"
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
            class:dim={highlighted && !curve.on && !focusMode}
            class:hide={highlighted && !curve.on && focusMode}
            d={curve.d}
          />
          {#if prefs.motion && (curve.health === 'ok' || curve.health === 'warn') && (!highlighted || curve.on)}
            <path class="flow-line {curve.health}" d={curve.d} />
          {/if}
        {/each}
        {#each curves as curve (curve.key)}
          {#if curve.health === 'crit' && curve.on}
            <g class="cross" transform="translate({curve.middle.x} {curve.middle.y})">
              <circle r="9" />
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
            class="topology-node {item.health} {kindClass(item)}"
            class:round={item.round}
            class:on={item.id === selected}
            class:dim={!lit(item.id) && !focusMode}
            class:hide={!lit(item.id) && focusMode}
            style:left="{at.x}px"
            style:top="{at.y}px"
            style:width="{node.width}px"
            style:height="{node.height}px"
            aria-pressed={item.id === selected}
            title={item.status}
            onclick={(event) => {
              event.stopPropagation();
              onselect(item.id === selected ? null : item.id);
            }}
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
  {:else if empty}
    <div class="topo-empty">{@render empty()}</div>
  {/if}

  {#if topBar}
    <div class="topo-bar">{@render topBar()}</div>
  {/if}

  {#if sidePanel}
    <aside class="topo-panel">{@render sidePanel()}</aside>
  {/if}

  {#if !isEmpty}
    <div class="topo-tools">
      <button
        type="button"
        class="tool-btn"
        aria-label={t('topology.zoomOut')}
        onclick={() => zoomAt(1 / 1.2)}
      >
        <Icon name="minus" size={14} />
      </button>
      <span class="zoom-pct text-code-small">{Math.round(zoom * 100)}%</span>
      <button
        type="button"
        class="tool-btn"
        aria-label={t('topology.zoomIn')}
        onclick={() => zoomAt(1.2)}
      >
        <Icon name="plus" size={14} />
      </button>
      <button type="button" class="tool-btn fit-btn" aria-label={t('topology.fit')} onclick={fit}>
        <Icon name="fit-view" size={14} />
      </button>
    </div>

    {#if legend.length > 0}
      <ul class="topo-legend">
        {#each legend as item (item.health)}
          <li>
            <svg width="20" height="8" aria-hidden="true">
              <path class="edge {item.health} lit" d="M1,4 L19,4" />
            </svg>
            {item.label}
          </li>
        {/each}
      </ul>
    {/if}
  {/if}
</div>

<style>
  .topo {
    position: relative;
    height: 100%;
    min-height: 480px;
    overflow: hidden;
    border-radius: var(--radius-card);
    border: 1px solid var(--color-border);
    background-color: var(--color-surface-sunken);
    background-image: radial-gradient(var(--color-chart-grid) 1px, transparent 1.2px);
    background-size: 22px 22px;
    cursor: grab;
    user-select: none;
  }

  .topo.is-pan {
    cursor: grabbing;
  }

  .topo.is-empty {
    cursor: default;
  }

  .topo-empty {
    position: absolute;
    inset: 0;
    display: grid;
    place-items: center;
    padding: 64px 24px 24px;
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
    pointer-events: none;
  }

  .column {
    position: absolute;
    top: 12px;
    text-align: left;
  }

  .edge {
    fill: none;
    stroke-width: 1.6;
    transition: opacity var(--duration-fast);
  }

  .edge.ok {
    stroke: var(--color-success);
    opacity: 0.55;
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
    opacity: 0.1;
  }

  .edge.hide,
  .topology-node.hide {
    opacity: 0.05;
    pointer-events: none;
  }

  .flow-line {
    fill: none;
    stroke-width: 2;
    stroke: var(--color-success);
    stroke-dasharray: 2 14;
    stroke-linecap: round;
    animation: flow 1.1s linear infinite;
  }

  .flow-line.warn {
    stroke: var(--color-warning);
    animation-duration: 2.2s;
  }

  @keyframes flow {
    to {
      stroke-dashoffset: -32;
    }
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

  .k-proxy .icon {
    background: var(--color-accent-background);
    color: var(--color-accent);
  }

  .k-profile .icon {
    background: var(--color-info-background);
    color: var(--color-info);
  }

  .k-tunnel .icon {
    background: var(--color-success-background);
    color: var(--color-success);
  }

  .k-exit .icon {
    background: var(--color-surface-raised);
    color: var(--color-text);
    border: 1px solid var(--color-border-strong);
    border-radius: 50%;
  }

  .text {
    display: flex;
    flex: 1 1 auto;
    flex-direction: column;
    min-width: 0;
  }

  .title {
    font-size: 13px;
    font-weight: 600;
    line-height: 17px;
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

  .topo-bar {
    position: absolute;
    top: 12px;
    left: 12px;
    z-index: 4;
    display: flex;
    gap: 6px;
    align-items: center;
    flex-wrap: wrap;
    padding: 4px;
    background: var(--color-surface);
    border: 1px solid var(--color-border-strong);
    border-radius: 9px;
    box-shadow: var(--shadow-floating);
    max-width: calc(100% - 24px);
    cursor: default;
  }

  .topo-panel {
    position: absolute;
    top: 12px;
    right: 12px;
    bottom: 64px;
    width: 330px;
    z-index: 5;
    display: flex;
    flex-direction: column;
    background: var(--color-surface);
    border: 1px solid var(--color-border-strong);
    border-radius: var(--radius-card);
    box-shadow: var(--shadow-floating);
    overflow: hidden;
    cursor: default;
    animation: slide-in 0.18s ease-out;
  }

  .topo-tools {
    position: absolute;
    left: 12px;
    bottom: 12px;
    z-index: 4;
    display: flex;
    align-items: center;
    gap: 4px;
    padding: 4px;
    background: var(--color-surface);
    border: 1px solid var(--color-border-strong);
    border-radius: 9px;
    box-shadow: var(--shadow-floating);
    cursor: default;
  }

  .tool-btn {
    display: grid;
    place-items: center;
    width: 28px;
    height: 28px;
    border: 0;
    border-radius: 6px;
    background: transparent;
    color: var(--color-text-secondary);
    cursor: pointer;
  }

  .tool-btn:hover {
    background: var(--color-hover);
    color: var(--color-text);
  }

  .zoom-pct {
    padding: 0 6px;
    color: var(--color-text-secondary);
    font-variant-numeric: tabular-nums;
  }

  .topo-legend {
    position: absolute;
    right: 12px;
    bottom: 12px;
    z-index: 4;
    display: flex;
    flex-wrap: wrap;
    gap: 12px;
    margin: 0;
    padding: 8px 12px;
    list-style: none;
    background: var(--color-surface);
    border: 1px solid var(--color-border-strong);
    border-radius: 9px;
    color: var(--color-text-secondary);
    font-size: 11.5px;
    cursor: default;
  }

  .topo-legend li {
    display: inline-flex;
    align-items: center;
    gap: 6px;
  }

  .topo-legend svg {
    position: static;
  }
</style>
