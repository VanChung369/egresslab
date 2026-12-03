<script lang="ts">
  import type { Snippet } from 'svelte';

  let { label, children }: { label: string; children: Snippet } = $props();
</script>

<div class="group" role="group" aria-label={label}>
  <span class="label text-overline">{label}</span>
  {@render children()}
</div>

<style>
  .group {
    display: flex;
    flex-direction: column;
    gap: 1px;
  }

  .label {
    padding: 14px 10px 6px;
  }
</style>
