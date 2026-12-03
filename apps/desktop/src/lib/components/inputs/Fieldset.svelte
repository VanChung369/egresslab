<script lang="ts">
  import type { Snippet } from 'svelte';

  let {
    legend,
    hideLegend = false,
    children
  }: { legend: string; hideLegend?: boolean; children: Snippet } = $props();
</script>

<fieldset class="fieldset">
  <legend class={hideLegend ? 'visually-hidden' : 'text-label legend'}>{legend}</legend>
  {@render children()}
</fieldset>

<style>
  .fieldset {
    min-width: 0;
    margin: 0;
    padding: 0;
    border: 0;
  }

  .legend {
    margin-bottom: 6px;
    padding: 0;
  }
</style>
