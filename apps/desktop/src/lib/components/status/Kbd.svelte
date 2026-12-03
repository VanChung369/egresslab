<script lang="ts">
  import type { Snippet } from 'svelte';

  let { children }: { children: Snippet } = $props();
</script>

<kbd class="kbd">{@render children()}</kbd>

<style>
  .kbd {
    padding: 0 5px;
    border-radius: 4px;
    border: 1px solid var(--color-border-strong);
    background: var(--color-surface-raised);
    color: var(--color-text-secondary);
    font-size: 11px;
    line-height: 16px;
    white-space: nowrap;
  }
</style>
