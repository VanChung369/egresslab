<script lang="ts">
  import type { Snippet } from 'svelte';

  // min: the narrowest a tile gets before the row wraps.
  let { min = 190, children }: { min?: number; children: Snippet } = $props();
</script>

<dl class="tiles" style:--tile-min="{min}px">{@render children()}</dl>

<style>
  .tiles {
    display: grid;
    grid-template-columns: repeat(auto-fit, minmax(min(var(--tile-min), 100%), 1fr));
    gap: 1px;
    margin: 0;
    overflow: hidden;
    border-radius: var(--radius-card);
    border: 1px solid var(--color-border);
    background: var(--color-border);
  }
</style>
