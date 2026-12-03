<script lang="ts">
  import type { Snippet } from 'svelte';
  import type { HTMLInputAttributes } from 'svelte/elements';

  type Props = Omit<HTMLInputAttributes, 'type' | 'checked'> & {
    checked?: boolean;
    children?: Snippet;
  };

  let { checked = $bindable(false), children, ...rest }: Props = $props();
</script>

{#if children}
  <label class="row">
    <input {...rest} type="checkbox" class="checkbox" bind:checked />
    <span>{@render children()}</span>
  </label>
{:else}
  <input {...rest} type="checkbox" class="checkbox" bind:checked />
{/if}

<style>
  .row {
    display: inline-flex;
    align-items: center;
    gap: 8px;
    cursor: pointer;
  }

  .checkbox {
    width: 15px;
    height: 15px;
    margin: 0;
    accent-color: var(--color-accent);
    cursor: pointer;
  }

  .checkbox:disabled {
    cursor: not-allowed;
  }
</style>
