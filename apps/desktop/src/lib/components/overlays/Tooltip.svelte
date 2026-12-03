<script lang="ts">
  import type { Snippet } from 'svelte';

  let { text, children }: { text: string; children: Snippet } = $props();
</script>

<span class="tooltip" data-tip={text}>{@render children()}</span>

<style>
  .tooltip {
    position: relative;
    display: inline-flex;
  }

  .tooltip:hover::after,
  .tooltip:focus-within::after {
    content: attr(data-tip);
    position: absolute;
    bottom: calc(100% + 6px);
    left: 50%;
    transform: translateX(-50%);
    z-index: var(--layer-tooltip);
    padding: 5px 8px;
    border-radius: 6px;
    background: var(--color-text);
    color: var(--color-background);
    font-family: var(--font-sans);
    font-size: 11.5px;
    font-weight: 500;
    line-height: 16px;
    white-space: nowrap;
    pointer-events: none;
  }
</style>
