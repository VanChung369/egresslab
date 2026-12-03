<script lang="ts">
  import type { Snippet } from 'svelte';
  import type { HTMLButtonAttributes } from 'svelte/elements';

  type Props = HTMLButtonAttributes & {
    selected?: boolean;
    count?: number | string;
    children: Snippet;
  };

  let { selected = false, count, children, type = 'button', ...rest }: Props = $props();
</script>

<button {...rest} {type} class="chip" class:on={selected} aria-pressed={selected}>
  {@render children()}
  {#if count !== undefined}
    <span class="count">{count}</span>
  {/if}
</button>

<style>
  .chip {
    display: inline-flex;
    align-items: center;
    gap: 6px;
    height: 28px;
    padding: 0 10px;
    border-radius: var(--radius-control);
    border: 1px solid var(--color-border);
    background: var(--color-surface);
    color: var(--color-text-secondary);
    font-size: 12px;
    font-weight: 500;
    white-space: nowrap;
    cursor: pointer;
  }

  .chip:hover {
    border-color: var(--color-border-strong);
    color: var(--color-text);
  }

  .on {
    border-color: var(--color-accent-border);
    background: var(--color-accent-background);
    color: var(--color-text);
  }

  .count {
    font-family: var(--font-mono);
    font-size: 11px;
    color: var(--color-text-muted);
  }
</style>
