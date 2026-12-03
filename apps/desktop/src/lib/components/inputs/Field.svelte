<script lang="ts">
  import type { Snippet } from 'svelte';

  let {
    label,
    for: id,
    hint,
    error,
    children
  }: { label: string; for: string; hint?: string; error?: string; children: Snippet } = $props();
</script>

<div class="field">
  <label class="text-label" for={id}>{label}</label>
  {@render children()}
  {#if error}
    <p class="error" id="{id}-message">{error}</p>
  {:else if hint}
    <p class="hint" id="{id}-message">{hint}</p>
  {/if}
</div>

<style>
  .field {
    display: flex;
    flex-direction: column;
    gap: 6px;
    min-width: 0;
  }

  .hint {
    font-size: 12px;
    line-height: 17px;
    color: var(--color-text-muted);
  }

  .error {
    font-size: 12px;
    line-height: 17px;
    color: var(--color-critical);
  }
</style>
