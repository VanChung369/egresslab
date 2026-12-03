<script lang="ts">
  import { seriesColor, type ChartSeries } from './series';

  let { items }: { items: readonly { label: string; series: ChartSeries; value?: string }[] } =
    $props();
</script>

<ul class="legend">
  {#each items as item (item.label)}
    <li>
      <span class="key" style:background={seriesColor[item.series]}></span>
      {item.label}
      {#if item.value}
        <span class="value">{item.value}</span>
      {/if}
    </li>
  {/each}
</ul>

<style>
  .legend {
    display: flex;
    flex-wrap: wrap;
    align-items: center;
    gap: 14px;
    margin: 0;
    padding: 0;
    list-style: none;
    font-size: 12px;
    color: var(--color-text-secondary);
  }

  li {
    display: inline-flex;
    align-items: center;
    gap: 6px;
  }

  .key {
    display: inline-block;
    width: 12px;
    height: 3px;
    border-radius: 2px;
  }

  .value {
    color: var(--color-text);
    font-variant-numeric: tabular-nums;
  }
</style>
