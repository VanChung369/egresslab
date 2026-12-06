<script lang="ts" generics="T extends string">
  import Icon from '$lib/components/icons/Icon.svelte';
  import type { IconName } from '$lib/components/icons';

  type Option = { value: T; label: string; icon?: IconName; disabled?: boolean };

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

  const name = $props.id();
</script>

<fieldset class="segmented">
  <legend class="visually-hidden">{label}</legend>
  {#each options as option (option.value)}
    <label class="segment" class:disabled={option.disabled}>
      <input
        type="radio"
        class="visually-hidden"
        {name}
        value={option.value}
        disabled={option.disabled}
        bind:group={value}
        onchange={() => onchange?.(option.value)}
      />
      {#if option.icon}
        <Icon name={option.icon} size={14} />
      {/if}
      {option.label}
    </label>
  {/each}
</fieldset>

<style>
  .segmented {
    display: inline-flex;
    flex-wrap: wrap;
    gap: 2px;
    min-width: 0;
    margin: 0;
    padding: 2px;
    border-radius: 8px;
    background: var(--color-surface-sunken);
    border: 1px solid var(--color-border);
  }

  .segment {
    position: relative;
    display: inline-flex;
    align-items: center;
    gap: 6px;
    height: 26px;
    padding: 0 10px;
    border-radius: 6px;
    color: var(--color-text-secondary);
    font-size: 12px;
    font-weight: 500;
    white-space: nowrap;
    cursor: pointer;
  }

  .segment:hover {
    color: var(--color-text);
  }

  .segment:has(:checked) {
    background: var(--color-surface-raised);
    color: var(--color-text);
    box-shadow: 0 0 0 1px var(--color-border-strong);
  }

  .segment:has(:focus-visible) {
    box-shadow: var(--focus-ring);
  }

  .segment.disabled {
    opacity: 0.45;
    cursor: not-allowed;
  }
</style>
