<script lang="ts">
  import { seriesColor, type ChartSeries } from './series';

  let {
    values,
    series = 'accent',
    label
  }: { values: readonly number[]; series?: ChartSeries; label: string } = $props();

  const path = $derived.by(() => {
    if (values.length < 2) return '';
    const min = Math.min(...values);
    const range = Math.max(...values) - min || 1;
    return values
      .map((value, index) => {
        const x = (index / (values.length - 1)) * 100;
        const y = 26 - ((value - min) / range) * 24;
        return `${index === 0 ? 'M' : 'L'}${x.toFixed(2)},${y.toFixed(2)}`;
      })
      .join(' ');
  });
</script>

<svg
  class="sparkline"
  viewBox="0 0 100 28"
  preserveAspectRatio="none"
  role="img"
  aria-label={label}
>
  <path d={path} style:stroke={seriesColor[series]} />
</svg>

<style>
  .sparkline {
    display: block;
    width: 100%;
    height: 28px;
    overflow: visible;
  }

  path {
    fill: none;
    stroke-width: 2;
    stroke-linecap: round;
    stroke-linejoin: round;
    vector-effect: non-scaling-stroke;
  }
</style>
