<script lang="ts">
  import type { Snippet } from 'svelte';

  let { label, children }: { label?: string; children: Snippet } = $props();

  const id = $props.id();
</script>

<div class="group">
  {#if label}
    <h2 class="label text-overline" id="{id}-label">{label}</h2>
  {/if}
  <ul class="items" aria-labelledby={label ? `${id}-label` : undefined}>
    {@render children()}
  </ul>
</div>

<style>
  .label {
    padding: 14px 10px 6px;
  }

  .items {
    display: flex;
    flex-direction: column;
    gap: 1px;
    margin: 0;
    padding: 0;
    list-style: none;
  }
</style>
