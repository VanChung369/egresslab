<script lang="ts">
  import Icon from '$lib/components/icons/Icon.svelte';
  import type { IconName } from '$lib/components/icons';
  import StatusDot from '$lib/components/status/StatusDot.svelte';
  import type { Tone } from '$lib/components/tone';

  let {
    href,
    icon,
    label,
    count,
    countTone,
    shortcut,
    dotTone,
    active = false,
    onclick
  }: {
    href?: string;
    icon: IconName;
    label: string;
    count?: number;
    countTone?: 'warning' | 'critical';
    shortcut?: string;
    dotTone?: Tone;
    active?: boolean;
    onclick?: () => void;
  } = $props();
</script>

{#snippet content()}
  <span class="icon"><Icon name={icon} /></span>
  <span class="label">{label}</span>
  {#if dotTone}
    <span class="count"><StatusDot tone={dotTone} /></span>
  {:else if shortcut}
    <span class="count">{shortcut}</span>
  {:else if count !== undefined}
    <span class="count {countTone ?? ''}">{count}</span>
  {/if}
{/snippet}

<li class="entry">
  {#if href}
    <a class="item" class:active {href} aria-current={active ? 'page' : undefined}>
      {@render content()}
    </a>
  {:else}
    <button
      type="button"
      class="item"
      class:active
      aria-current={active ? 'page' : undefined}
      {onclick}
    >
      {@render content()}
    </button>
  {/if}
</li>

<style>
  .item {
    display: flex;
    align-items: center;
    gap: 10px;
    width: 100%;
    height: 34px;
    padding: 0 10px;
    border: 0;
    border-radius: var(--radius-control);
    background: transparent;
    color: var(--color-text-secondary);
    font-size: 13px;
    font-weight: 500;
    text-align: left;
    text-decoration: none;
    cursor: pointer;
  }

  .item:hover {
    background: var(--color-hover);
    color: var(--color-text);
    text-decoration: none;
  }

  .active {
    background: var(--color-surface-raised);
    color: var(--color-text);
    box-shadow: inset 0 0 0 1px var(--color-border);
  }

  .item:focus-visible {
    box-shadow: var(--focus-ring);
  }

  .icon {
    display: inline-grid;
  }

  .active .icon {
    color: var(--color-accent);
  }

  .label {
    flex: 1 1 auto;
    min-width: 0;
    overflow: hidden;
    text-overflow: ellipsis;
    white-space: nowrap;
  }

  .count {
    font-family: var(--font-mono);
    font-size: 11px;
    color: var(--color-text-muted);
  }

  .count.warning {
    color: var(--color-warning);
  }

  .count.critical {
    color: var(--color-critical);
  }
</style>
