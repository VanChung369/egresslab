<script lang="ts">
  import { getContext, type Snippet } from 'svelte';
  import Icon from '$lib/components/icons/Icon.svelte';
  import type { IconName } from '$lib/components/icons';
  import Kbd from '../status/Kbd.svelte';

  let {
    icon,
    shortcut,
    danger = false,
    disabled = false,
    title,
    checked,
    onselect,
    children
  }: {
    icon?: IconName;
    shortcut?: string;
    danger?: boolean;
    disabled?: boolean;
    title?: string;
    checked?: boolean;
    onselect?: () => void;
    children: Snippet;
  } = $props();

  const menu = getContext<{ close: () => void } | undefined>('menu');

  function select(): void {
    menu?.close();
    onselect?.();
  }
</script>

<button
  type="button"
  role={checked === undefined ? 'menuitem' : 'menuitemradio'}
  aria-checked={checked}
  class="item"
  class:danger
  {disabled}
  {title}
  onclick={select}
>
  {#if icon}
    <span class="icon"><Icon name={icon} /></span>
  {/if}
  <span class="label">{@render children()}</span>
  {#if shortcut}
    <Kbd>{shortcut}</Kbd>
  {/if}
  {#if checked !== undefined}
    <span class="check" class:visible={checked}><Icon name="check" size={14} /></span>
  {/if}
</button>

<style>
  .item {
    display: flex;
    align-items: center;
    gap: 8px;
    width: 100%;
    height: 30px;
    padding: 0 8px;
    border: 0;
    border-radius: 6px;
    background: transparent;
    color: var(--color-text);
    font-size: 13px;
    text-align: left;
    white-space: nowrap;
    cursor: pointer;
  }

  .item:hover,
  .item:focus-visible {
    background: var(--color-pressed);
    box-shadow: none;
  }

  .icon {
    display: inline-grid;
    color: var(--color-text-secondary);
  }

  .label {
    flex: 1 1 auto;
  }

  .check {
    display: inline-grid;
    color: var(--color-accent);
    visibility: hidden;
  }

  .check.visible {
    visibility: visible;
  }

  .danger,
  .danger .icon {
    color: var(--color-critical);
  }

  .item:disabled {
    background: transparent;
    color: var(--color-text-muted);
    cursor: not-allowed;
  }
</style>
