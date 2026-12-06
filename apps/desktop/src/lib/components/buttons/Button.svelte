<script lang="ts">
  import type { Snippet } from 'svelte';
  import type { HTMLButtonAttributes } from 'svelte/elements';
  import Icon from '$lib/components/icons/Icon.svelte';
  import type { IconName } from '$lib/components/icons';

  type Props = HTMLButtonAttributes & {
    variant?: 'secondary' | 'primary' | 'ghost' | 'danger';
    size?: 'lg' | 'md' | 'sm' | 'xs';
    icon?: IconName;
    trailingIcon?: IconName;
    label?: string;
    busy?: boolean;
    children?: Snippet;
  };

  let {
    variant = 'secondary',
    size = 'md',
    icon,
    trailingIcon,
    label,
    busy = false,
    children,
    type = 'button',
    disabled,
    ...rest
  }: Props = $props();

  const iconSize = $derived(size === 'xs' ? 12 : size === 'sm' ? 14 : 16);
</script>

<button
  {...rest}
  {type}
  class="button {variant} {size}"
  class:icon-only={!children}
  aria-label={children ? undefined : label}
  aria-busy={busy || undefined}
  disabled={disabled || busy}
>
  {#if busy}
    <Icon name="loader" size={iconSize} spin />
  {:else if icon}
    <Icon name={icon} size={iconSize} />
  {/if}
  {@render children?.()}
  {#if !busy && trailingIcon}
    <Icon name={trailingIcon} size={iconSize} />
  {/if}
</button>

<style>
  .button {
    display: inline-flex;
    align-items: center;
    justify-content: center;
    gap: 6px;
    height: 32px;
    padding: 0 12px;
    border-radius: var(--radius-control);
    border: 1px solid var(--color-border-strong);
    background: var(--color-surface-raised);
    color: var(--color-text);
    font-size: 13px;
    font-weight: 500;
    cursor: pointer;
    white-space: nowrap;
    text-decoration: none;
    transition:
      background var(--duration-fast),
      border-color var(--duration-fast),
      color var(--duration-fast);
  }

  .button:hover {
    background: var(--color-pressed);
  }

  .button:active {
    transform: translateY(0.5px);
  }

  .primary {
    background: var(--color-accent);
    border-color: var(--color-accent);
    color: var(--color-on-accent);
  }

  .primary:hover {
    background: var(--color-accent);
    filter: brightness(1.08);
  }

  .ghost {
    background: transparent;
    border-color: transparent;
    color: var(--color-text-secondary);
  }

  .ghost:hover {
    background: var(--color-hover);
    color: var(--color-text);
  }

  .danger {
    background: var(--color-critical-background);
    border-color: var(--color-critical-border);
    color: var(--color-critical);
  }

  .danger:hover {
    background: var(--color-critical-background);
    filter: brightness(1.15);
  }

  .lg {
    height: 38px;
    padding: 0 16px;
    font-size: 14px;
  }

  .sm {
    height: 28px;
    padding: 0 10px;
    font-size: 12px;
    border-radius: 6px;
  }

  .xs {
    height: 24px;
    padding: 0 8px;
    font-size: 12px;
    border-radius: 6px;
    gap: 4px;
  }

  .icon-only {
    width: 32px;
    padding: 0;
  }

  .icon-only.lg {
    width: 38px;
  }

  .icon-only.sm {
    width: 28px;
  }

  .icon-only.xs {
    width: 24px;
  }

  .button:disabled {
    opacity: 0.45;
    cursor: not-allowed;
    filter: none;
    transform: none;
  }
</style>
