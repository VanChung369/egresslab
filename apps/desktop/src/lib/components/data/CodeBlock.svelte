<script lang="ts">
  import type { Snippet } from 'svelte';

  let { children }: { children: Snippet } = $props();
</script>

<pre class="code"><code>{@render children()}</code></pre>

<style>
  .code {
    margin: 0;
    padding: 12px 14px;
    overflow: auto;
    border-radius: 8px;
    border: 1px solid var(--color-border);
    background: var(--color-surface-sunken);
    color: var(--color-text-secondary);
    font-family: var(--font-mono);
    font-size: 12px;
    line-height: 19px;
    font-variant-ligatures: none;
    white-space: pre;
  }

  code {
    font: inherit;
  }

  .code :global(b) {
    color: var(--color-text);
    font-weight: 500;
  }
</style>
