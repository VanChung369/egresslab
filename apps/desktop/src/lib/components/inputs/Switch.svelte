<script lang="ts">
  import type { HTMLButtonAttributes } from 'svelte/elements';

  type Props = Omit<HTMLButtonAttributes, 'role' | 'onclick'> & {
    checked?: boolean;
    locked?: boolean;
    label?: string;
    onchange?: (checked: boolean) => void;
  };

  let { checked = $bindable(false), locked = false, label, onchange, ...rest }: Props = $props();

  function toggle(): void {
    if (locked) return;
    checked = !checked;
    onchange?.(checked);
  }
</script>

<button
  {...rest}
  type="button"
  role="switch"
  class="switch"
  class:on={checked}
  class:locked
  aria-checked={checked}
  aria-label={label}
  aria-disabled={locked || undefined}
  onclick={toggle}
></button>

<style>
  .switch {
    position: relative;
    flex: none;
    width: 34px;
    height: 20px;
    padding: 0;
    border: 0;
    border-radius: 10px;
    background: var(--color-border-strong);
    cursor: pointer;
    transition: background var(--duration-fast);
  }

  .switch::after {
    content: '';
    position: absolute;
    top: 3px;
    left: 3px;
    width: 14px;
    height: 14px;
    border-radius: 50%;
    background: #ffffff;
    box-shadow: 0 1px 2px rgba(0, 0, 0, 0.3);
    transition: transform var(--duration-fast);
  }

  .on {
    background: var(--color-accent);
  }

  .on::after {
    transform: translateX(14px);
  }

  .locked,
  .switch:disabled {
    opacity: 0.75;
    cursor: not-allowed;
  }
</style>
