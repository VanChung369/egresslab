<script lang="ts" generics="T extends string">
  import Icon from '$lib/components/icons/Icon.svelte';
  import type { IconName } from '$lib/components/icons';

  type Option = { value: T; label: string; icon?: IconName };

  let {
    value = $bindable(),
    options,
    label,
    onchange
  }: {
    value: T;
    options: readonly Option[];
    label: string;
    onchange?: (value: T) => void;
  } = $props();

  function select(next: T): void {
    value = next;
    onchange?.(next);
  }
</script>

<div class="segmented" role="group" aria-label={label}>
  {#each options as option (option.value)}
    <button
      type="button"
      class:on={option.value === value}
      aria-pressed={option.value === value}
      onclick={() => select(option.value)}
    >
      {#if option.icon}
        <Icon name={option.icon} size={14} />
      {/if}
      {option.label}
    </button>
  {/each}
</div>

<style>
  .segmented {
    display: inline-flex;
    flex-wrap: wrap;
    gap: 2px;
    padding: 2px;
    border-radius: 8px;
    background: var(--color-surface-sunken);
    border: 1px solid var(--color-border);
  }

  button {
    display: inline-flex;
    align-items: center;
    gap: 6px;
    height: 26px;
    padding: 0 10px;
    border: 0;
    border-radius: 6px;
    background: transparent;
    color: var(--color-text-secondary);
    font-size: 12px;
    font-weight: 500;
    white-space: nowrap;
    cursor: pointer;
  }

  button:hover {
    color: var(--color-text);
  }

  .on {
    background: var(--color-surface-raised);
    color: var(--color-text);
    box-shadow: 0 0 0 1px var(--color-border-strong);
  }
</style>
