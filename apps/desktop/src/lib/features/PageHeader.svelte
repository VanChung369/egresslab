<script lang="ts">
  import type { Snippet } from 'svelte';

  let { title, description, actions }: { title: string; description: string; actions?: Snippet } =
    $props();
</script>

<header class="page-header">
  <div class="heading">
    <h1>{title}</h1>
    <p class="text-secondary">{description}</p>
  </div>
  {#if actions}
    <div class="actions">{@render actions()}</div>
  {/if}
</header>

<style>
  .page-header {
    display: flex;
    flex-wrap: wrap;
    align-items: flex-end;
    justify-content: space-between;
    gap: var(--space-lg);
  }

  .heading {
    display: flex;
    flex-direction: column;
    gap: var(--space-xs);
    max-width: 720px;
  }

  .actions {
    display: flex;
    gap: var(--space-sm);
  }
</style>
