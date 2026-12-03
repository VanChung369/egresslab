<script lang="ts" generics="T extends string">
  import type { HTMLSelectAttributes } from 'svelte/elements';
  import Icon from '$lib/components/icons/Icon.svelte';

  type Option = { value: T; label: string; disabled?: boolean };
  type Props = Omit<HTMLSelectAttributes, 'value' | 'size'> & {
    value?: T;
    options: readonly Option[];
    compact?: boolean;
  };

  let { value = $bindable(), options, compact = false, ...rest }: Props = $props();
</script>

<span class="select-wrap">
  <select {...rest} bind:value class="select" class:compact>
    {#each options as option (option.value)}
      <option value={option.value} disabled={option.disabled}>{option.label}</option>
    {/each}
  </select>
  <span class="chevron">
    <Icon name="chevron-down" size={14} />
  </span>
</span>

<style>
  .select-wrap {
    position: relative;
    display: inline-flex;
    min-width: 0;
  }

  .select {
    appearance: none;
    -webkit-appearance: none;
    height: 32px;
    width: 100%;
    padding: 0 28px 0 10px;
    border-radius: var(--radius-control);
    border: 1px solid var(--color-border-strong);
    background: var(--color-surface-sunken);
    color: var(--color-text);
    font-size: 13px;
    cursor: pointer;
    transition: border-color var(--duration-fast);
  }

  .compact {
    height: 28px;
    font-size: 12px;
    border-radius: 6px;
  }

  .select:hover {
    border-color: var(--color-text-muted);
  }

  .select:focus,
  .select:focus-visible {
    border-color: var(--color-accent);
    box-shadow: 0 0 0 3px var(--color-accent-background);
  }

  .select:disabled {
    opacity: 0.6;
    cursor: not-allowed;
  }

  .chevron {
    position: absolute;
    right: 8px;
    top: 50%;
    transform: translateY(-50%);
    color: var(--color-text-muted);
    pointer-events: none;
  }
</style>
