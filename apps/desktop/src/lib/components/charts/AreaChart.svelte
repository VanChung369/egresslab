<script lang="ts">
  import { seriesColor, type ChartSeries } from './series';

  type Point = { at: number; values: readonly number[] };

  let {
    points,
    series,
    from,
    to,
    gapMs,
    label,
    emptyLabel,
    tableLabel,
    timeLabel,
    formatValue,
    formatTime,
    height = 220
  }: {
    points: readonly Point[];
    series: readonly { label: string; series: ChartSeries }[];
    from: number;
    to: number;
    // Two points further apart than this are not joined: nothing was measured between them.
    gapMs: number;
    label: string;
    emptyLabel: string;
    tableLabel: string;
    timeLabel: string;
    formatValue: (value: number) => string;
    formatTime: (at: number) => string;
    height?: number;
  } = $props();

  const margin = { top: 12, right: 16, bottom: 26, left: 72 };
  const yTicks = 4;
  const xTicks = 5;
  const bytesStep = 1000; // bytesText's decimal units

  let width = $state(0);
  let hoverAt = $state<number | null>(null);

  const plotWidth = $derived(Math.max(0, width - margin.left - margin.right));
  const plotHeight = $derived(height - margin.top - margin.bottom);
  const shown = $derived(points.filter((point) => point.at >= from && point.at <= to));

  // A round ceiling in the value's own unit, so that the ticks read as whole numbers.
  const top = $derived.by(() => {
    const max = Math.max(0, ...shown.flatMap((point) => point.values));
    if (max <= 0) return yTicks;
    let unit = 1;
    while (max / unit >= bytesStep) unit *= bytesStep;
    const scaled = max / unit;
    const magnitude = 10 ** Math.floor(Math.log10(scaled));
    const step = [1, 2, 2.5, 5, 10].find((candidate) => candidate * magnitude >= scaled) ?? 10;
    // Below a kilobyte a tick cannot be a fraction of a byte.
    if (unit === 1) return Math.ceil((step * magnitude) / yTicks) * yTicks;
    return step * magnitude * unit;
  });

  const x = (at: number) => margin.left + ((at - from) / Math.max(1, to - from)) * plotWidth;
  const y = (value: number) => margin.top + plotHeight - (value / top) * plotHeight;

  const segments = $derived.by(() => {
    const out: Point[][] = [];
    for (const point of shown) {
      const current = out.at(-1);
      const previous = current?.at(-1);
      if (current && previous && point.at - previous.at <= gapMs) current.push(point);
      else out.push([point]);
    }
    return out;
  });

  function line(segment: Point[], index: number): string {
    return segment
      .map(
        (point, n) =>
          `${n === 0 ? 'M' : 'L'}${x(point.at).toFixed(1)},${y(point.values[index]).toFixed(1)}`
      )
      .join(' ');
  }

  function area(segment: Point[], index: number): string {
    const base = y(0).toFixed(1);
    const first = x(segment[0].at).toFixed(1);
    const last = x(segment[segment.length - 1].at).toFixed(1);
    return `${line(segment, index)} L${last},${base} L${first},${base} Z`;
  }

  const yAxis = $derived(
    Array.from({ length: yTicks + 1 }, (_, n) => {
      const value = (top / yTicks) * n;
      return { value, y: y(value) };
    })
  );

  const xAxis = $derived(
    Array.from({ length: xTicks }, (_, n) => {
      const at = from + ((to - from) / (xTicks - 1)) * n;
      return { at, x: x(at) };
    })
  );

  function onpointermove(event: PointerEvent): void {
    if (shown.length === 0) return;
    const bounds = (event.currentTarget as SVGElement).getBoundingClientRect();
    const at = from + ((event.clientX - bounds.left - margin.left) / plotWidth) * (to - from);
    let nearest = shown[0];
    for (const point of shown)
      if (Math.abs(point.at - at) < Math.abs(nearest.at - at)) nearest = point;
    hoverAt = nearest.at;
  }

  // By time: the points shift on every poll, an index would drift to another one.
  const hovered = $derived(shown.find((point) => point.at === hoverAt));
  const tipLeft = $derived(hovered ? x(hovered.at) : 0);
</script>

<div class="chart" bind:clientWidth={width} style:height="{height}px">
  {#if shown.length === 0}
    <p class="empty text-secondary">{emptyLabel}</p>
  {/if}
  {#if width > 0}
    <svg
      {width}
      {height}
      role="img"
      aria-label={label}
      {onpointermove}
      onpointerleave={() => (hoverAt = null)}
    >
      {#each yAxis as tick (tick.value)}
        <line class="grid" x1={margin.left} x2={width - margin.right} y1={tick.y} y2={tick.y} />
        {#if shown.length > 0}
          <text
            class="tick"
            x={margin.left - 8}
            y={tick.y}
            text-anchor="end"
            dominant-baseline="middle">{formatValue(tick.value)}</text
          >
        {/if}
      {/each}
      {#each xAxis as tick (tick.at)}
        <text class="tick" x={tick.x} y={height - 6} text-anchor="middle"
          >{formatTime(tick.at)}</text
        >
      {/each}
      {#each series as item, index (item.label)}
        {#each segments as segment, n (n)}
          {#if segment.length === 1}
            <circle
              cx={x(segment[0].at)}
              cy={y(segment[0].values[index])}
              r="2"
              style:fill={seriesColor[item.series]}
            />
          {:else}
            <path class="area" d={area(segment, index)} style:fill={seriesColor[item.series]} />
            <path class="line" d={line(segment, index)} style:stroke={seriesColor[item.series]} />
          {/if}
        {/each}
      {/each}
      {#if hovered}
        <line
          class="crosshair"
          x1={tipLeft}
          x2={tipLeft}
          y1={margin.top}
          y2={margin.top + plotHeight}
        />
        {#each series as item, index (item.label)}
          <circle
            class="marker"
            cx={tipLeft}
            cy={y(hovered.values[index])}
            r="4"
            style:fill={seriesColor[item.series]}
          />
        {/each}
      {/if}
    </svg>
  {/if}
  {#if hovered}
    <div
      class="tooltip"
      class:flip={tipLeft > width / 2}
      style:left="{tipLeft}px"
      style:top="{margin.top}px"
    >
      <p class="text-caption">{formatTime(hovered.at)}</p>
      {#each series as item, index (item.label)}
        <p class="row">
          <span class="key" style:background={seriesColor[item.series]}></span>
          <strong>{formatValue(hovered.values[index])}</strong>
          <span class="text-secondary">{item.label}</span>
        </p>
      {/each}
    </div>
  {/if}
</div>

{#if shown.length > 0}
  <details class="table-view">
    <summary class="text-caption">{tableLabel}</summary>
    <div class="table-scroll">
      <table>
        <thead>
          <tr>
            <th>{timeLabel}</th>
            {#each series as item (item.label)}
              <th class="numeric">{item.label}</th>
            {/each}
          </tr>
        </thead>
        <tbody>
          {#each [...shown].reverse() as point (point.at)}
            <tr>
              <td>{formatTime(point.at)}</td>
              {#each point.values as value, index (index)}
                <td class="numeric">{formatValue(value)}</td>
              {/each}
            </tr>
          {/each}
        </tbody>
      </table>
    </div>
  </details>
{/if}

<style>
  .chart {
    position: relative;
    width: 100%;
    min-width: 0;
  }

  svg {
    display: block;
    overflow: visible;
  }

  .empty {
    position: absolute;
    inset: 0;
    display: grid;
    place-items: center;
    margin: 0;
    font-size: 13px;
  }

  .grid {
    stroke: var(--color-chart-grid);
    stroke-width: 1;
  }

  .tick {
    fill: var(--color-text-muted);
    font-size: 11px;
    font-variant-numeric: tabular-nums;
  }

  .area {
    opacity: 0.14;
    stroke: none;
  }

  .line {
    fill: none;
    stroke-width: 2;
    stroke-linecap: round;
    stroke-linejoin: round;
  }

  .crosshair {
    stroke: var(--color-border-strong);
    stroke-width: 1;
  }

  .marker {
    stroke: var(--color-surface);
    stroke-width: 2;
  }

  .tooltip {
    position: absolute;
    z-index: 2;
    display: flex;
    flex-direction: column;
    gap: 2px;
    min-width: 150px;
    margin-left: 12px;
    padding: 8px 10px;
    border-radius: 8px;
    border: 1px solid var(--color-border-strong);
    background: var(--color-surface-raised);
    box-shadow: var(--shadow-floating);
    font-size: 12px;
    pointer-events: none;
  }

  .tooltip.flip {
    transform: translateX(calc(-100% - 24px));
  }

  .row {
    display: flex;
    align-items: center;
    gap: 6px;
    font-variant-numeric: tabular-nums;
  }

  .key {
    display: inline-block;
    width: 10px;
    height: 2px;
    border-radius: 1px;
  }

  .table-view {
    margin-top: 8px;
  }

  summary {
    cursor: pointer;
  }

  .table-scroll {
    max-height: 220px;
    margin-top: 6px;
    overflow: auto;
  }

  table {
    width: 100%;
    border-collapse: collapse;
    font-size: 12px;
  }

  th,
  td {
    padding: 4px 8px;
    border-bottom: 1px solid var(--color-border);
    text-align: left;
    white-space: nowrap;
  }

  th {
    color: var(--color-text-muted);
    font-weight: 500;
  }

  .numeric {
    text-align: right;
    font-variant-numeric: tabular-nums;
  }
</style>
