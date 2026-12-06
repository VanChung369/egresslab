<script lang="ts">
  import type { Snippet } from 'svelte';

  let {
    title,
    description,
    actions,
    stacked = false
  }: {
    title: string;
    description: string;
    actions?: Snippet;
    stacked?: boolean;
  } = $props();
</script>

<header class="page-header" class:stacked>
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
    flex-wrap: wrap;
    gap: var(--space-sm);
  }

  .stacked {
    flex-direction: column;
    align-items: flex-start;
  }
  .stacked .heading {
    max-width: none;
  }
</style>
