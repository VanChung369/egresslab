<script lang="ts">
  import type { Snippet } from 'svelte';
  import Icon from '$lib/components/icons/Icon.svelte';

  let {
    active = false,
    direction = 'asc',
    onclick,
    children
  }: {
    active?: boolean;
    direction?: 'asc' | 'desc';
    onclick: () => void;
    children: Snippet;
  } = $props();
</script>

<button type="button" class="sort" class:active {onclick}>
  {@render children()}
  {#if active}
    <span class="arrow" class:down={direction === 'desc'}>
      <Icon name="arrow-up" size={12} />
    </span>
  {/if}
</button>

<style>
  .sort {
    display: inline-flex;
    align-items: center;
    gap: 4px;
    padding: 0;
    border: 0;
    border-radius: 4px;
    background: transparent;
    color: inherit;
    font: inherit;
    cursor: pointer;
  }

  .sort:hover,
  .active {
    color: var(--color-text);
  }

  .arrow {
    display: inline-grid;
  }

  .down {
    transform: rotate(180deg);
  }
</style>
