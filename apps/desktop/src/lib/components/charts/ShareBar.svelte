<script lang="ts">
  import { seriesColor, type ChartSeries } from './series';

  let {
    segments,
    label,
    of
  }: {
    segments: readonly { value: number; series: ChartSeries }[];
    label: string;
    // The whole the segments are a share of; their own sum by default.
    of?: number;
  } = $props();

  const total = $derived(
    of ?? segments.reduce((sum, segment) => sum + Math.max(0, segment.value), 0)
  );
</script>

<span class="bar" role="img" aria-label={label}>
  {#each segments as segment, index (index)}
    <span
      style:width={total > 0 ? `${(Math.max(0, segment.value) / total) * 100}%` : '0'}
      style:background={seriesColor[segment.series]}
    ></span>
  {/each}
</span>

<style>
  .bar {
    display: flex;
    gap: 2px;
    min-width: 60px;
    height: 6px;
    overflow: hidden;
    border-radius: 3px;
    background: var(--color-surface-sunken);
  }

  span span {
    display: block;
    height: 100%;
    border-radius: 3px;
  }
</style>
