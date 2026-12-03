<script lang="ts">
  import type { Snippet } from 'svelte';
  import type { HTMLButtonAttributes } from 'svelte/elements';
  import Icon from '$lib/components/icons/Icon.svelte';

  type Props = HTMLButtonAttributes & { chevron?: boolean; children: Snippet };

  let { chevron = false, children, type = 'button', ...rest }: Props = $props();
</script>

<button {...rest} {type} class="text-button">
  {@render children()}
  {#if chevron}
    <Icon name="chevron-right" size={12} />
  {/if}
</button>

<style>
  .text-button {
    display: inline-flex;
    align-items: center;
    gap: 4px;
    padding: 0;
    border: 0;
    background: transparent;
    color: var(--color-accent);
    font-size: inherit;
    font-weight: 500;
    cursor: pointer;
  }

  .text-button:hover {
    text-decoration: underline;
  }

  .text-button:disabled {
    opacity: 0.45;
    cursor: not-allowed;
    text-decoration: none;
  }
</style>
