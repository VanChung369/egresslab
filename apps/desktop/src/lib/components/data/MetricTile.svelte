<script lang="ts">
  import type { Snippet } from 'svelte';

  let {
    label,
    value,
    unit,
    context,
    children,
    onclick
  }: {
    label: string;
    value: string | number;
    unit?: string;
    context?: Snippet;
    children?: Snippet;
    onclick?: () => void;
  } = $props();
</script>

<div class="tile" class:interactive={onclick}>
  <dt class="text-label">
    {#if onclick}
      <button type="button" class="open" {onclick}>{label}</button>
    {:else}
      {label}
    {/if}
  </dt>
  <dd class="value">
    <span class="text-metric">{value}</span>
    {#if unit}
      <span class="text-secondary">{unit}</span>
    {/if}
  </dd>
  {#if context}
    <dd class="context">{@render context()}</dd>
  {/if}
  {#if children}
    <dd>{@render children()}</dd>
  {/if}
</div>

<style>
  .tile {
    position: relative;
    display: flex;
    flex-direction: column;
    gap: 4px;
    min-width: 0;
    padding: 14px 16px 16px;
    background: var(--color-surface);
    color: var(--color-text);
    /* Each tile draws its left and top divider and sits 1px over the cell before it, so the grid clips
       the outer ones and the cells a short last row leaves empty stay plain. */
    margin: -1px 0 0 -1px;
    box-shadow:
      inset 1px 0 0 var(--color-border),
      inset 0 1px 0 var(--color-border);
  }

  dd {
    margin: 0;
  }

  .open {
    padding: 0;
    border: 0;
    background: none;
    color: inherit;
    font: inherit;
    text-align: left;
    cursor: pointer;
  }

  .open::after {
    content: '';
    position: absolute;
    inset: 0;
  }

  .open:focus-visible {
    box-shadow: none;
  }

  .interactive:hover {
    background: var(--color-surface-raised);
  }

  .interactive:has(.open:focus-visible) {
    box-shadow: var(--focus-ring-inset);
  }

  .value {
    display: flex;
    align-items: baseline;
    gap: 6px;
  }

  .context {
    display: flex;
    align-items: center;
    gap: 6px;
    min-height: 18px;
    font-size: 12px;
    color: var(--color-text-secondary);
  }
</style>
