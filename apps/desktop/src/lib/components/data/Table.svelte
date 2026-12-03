<script lang="ts">
  import type { Snippet } from 'svelte';

  let {
    label,
    interactive = false,
    compact = false,
    children
  }: { label?: string; interactive?: boolean; compact?: boolean; children: Snippet } = $props();
</script>

<div class="table-wrap">
  <table class="table" class:interactive class:compact aria-label={label}>
    {@render children()}
  </table>
</div>

<style>
  .table-wrap {
    overflow: auto;
  }

  .table {
    width: 100%;
    border-collapse: separate;
    border-spacing: 0;
    font-size: 13px;
  }

  .table :global(th) {
    position: sticky;
    top: 0;
    z-index: 1;
    height: 38px;
    padding: 0 12px;
    border-bottom: 1px solid var(--color-border);
    background: var(--color-surface);
    color: var(--color-text-muted);
    font-size: 12px;
    font-weight: 500;
    text-align: left;
    white-space: nowrap;
  }

  .table :global(td) {
    height: 46px;
    padding: 0 12px;
    border-bottom: 1px solid var(--color-border);
    vertical-align: middle;
    white-space: nowrap;
  }

  .compact :global(td) {
    height: var(--layout-table-row-height-compact);
  }

  .table :global(th:first-child),
  .table :global(td:first-child) {
    padding-left: 16px;
  }

  .table :global(th:last-child),
  .table :global(td:last-child) {
    padding-right: 16px;
  }

  .table :global(tbody tr:last-child td) {
    border-bottom: 0;
  }

  .interactive :global(tbody tr) {
    cursor: pointer;
  }

  .interactive :global(tbody tr:hover td) {
    background: var(--color-hover);
  }

  .table :global(tbody tr.selected td) {
    background: var(--color-accent-background);
  }

  .table :global(tbody tr.open td) {
    background: var(--color-surface-raised);
  }

  .table :global(.numeric) {
    text-align: right;
    font-variant-numeric: tabular-nums;
  }
</style>
