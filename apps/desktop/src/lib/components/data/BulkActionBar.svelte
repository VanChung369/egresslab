<script lang="ts">
  import type { Snippet } from 'svelte';

  let { summary, children }: { summary: string; children: Snippet } = $props();
</script>

<div class="bulk-bar" role="toolbar" aria-label={summary}>
  <span class="summary">{summary}</span>
  {@render children()}
</div>

<style>
  .bulk-bar {
    display: flex;
    flex-wrap: wrap;
    align-items: center;
    gap: 8px;
    padding: 8px 12px 8px 16px;
    border-bottom: 1px solid var(--color-accent-border);
    background: var(--color-accent-background);
  }

  .summary {
    font-weight: 500;
    margin-right: 4px;
  }
</style>
