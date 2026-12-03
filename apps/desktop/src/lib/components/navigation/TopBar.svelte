<script lang="ts">
  import type { Snippet } from 'svelte';

  let { children, actions }: { children?: Snippet; actions?: Snippet } = $props();
</script>

<header class="top-bar">
  <div class="start">{@render children?.()}</div>
  {#if actions}
    <div class="end">{@render actions()}</div>
  {/if}
</header>

<style>
  .top-bar {
    display: flex;
    align-items: center;
    gap: 12px;
    flex: 0 0 var(--layout-topbar-height);
    height: var(--layout-topbar-height);
    padding: 0 20px 0 24px;
    border-bottom: 1px solid var(--color-border);
    background: var(--color-background);
  }

  .start {
    display: flex;
    align-items: center;
    gap: 12px;
    flex: 1 1 auto;
    min-width: 0;
  }

  .end {
    display: flex;
    align-items: center;
    gap: 8px;
  }
</style>
