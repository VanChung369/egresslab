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

{#snippet content()}
  <span class="text-label">{label}</span>
  <span class="value">
    <span class="text-metric">{value}</span>
    {#if unit}
      <span class="text-secondary">{unit}</span>
    {/if}
  </span>
  {#if context}
    <span class="context">{@render context()}</span>
  {/if}
  {@render children?.()}
{/snippet}

{#if onclick}
  <button type="button" class="tile interactive" {onclick}>{@render content()}</button>
{:else}
  <div class="tile">{@render content()}</div>
{/if}

<style>
  .tile {
    display: flex;
    flex-direction: column;
    gap: 4px;
    min-width: 0;
    padding: 14px 16px 16px;
    border: 0;
    background: var(--color-surface);
    color: var(--color-text);
    text-align: left;
  }

  .interactive {
    cursor: pointer;
  }

  .interactive:hover {
    background: var(--color-surface-raised);
  }

  .interactive:focus-visible {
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
