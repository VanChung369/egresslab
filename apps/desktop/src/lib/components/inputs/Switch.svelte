<script lang="ts">
  import type { HTMLInputAttributes } from 'svelte/elements';

  type Props = Omit<HTMLInputAttributes, 'type' | 'role' | 'checked' | 'onchange' | 'onclick'> & {
    checked?: boolean;
    locked?: boolean;
    label?: string;
    onchange?: (checked: boolean) => void;
  };

  let { checked = $bindable(false), locked = false, label, onchange, ...rest }: Props = $props();

  function guard(event: MouseEvent): void {
    if (locked) event.preventDefault();
  }
</script>

<span class="switch" class:locked>
  <input
    {...rest}
    type="checkbox"
    role="switch"
    class="track"
    aria-label={label}
    aria-disabled={locked || undefined}
    bind:checked
    onclick={guard}
    onchange={() => onchange?.(checked)}
  />
  <span class="thumb" aria-hidden="true"></span>
</span>

<style>
  .switch {
    position: relative;
    display: inline-flex;
    flex: none;
  }

  .track {
    width: 34px;
    height: 20px;
    margin: 0;
    border: 0;
    border-radius: 10px;
    background: var(--color-border-strong);
    appearance: none;
    cursor: pointer;
    transition: background var(--duration-fast);
  }

  .thumb {
    position: absolute;
    top: 3px;
    left: 3px;
    width: 14px;
    height: 14px;
    border-radius: 50%;
    background: #ffffff;
    box-shadow: 0 1px 2px rgba(0, 0, 0, 0.3);
    pointer-events: none;
    transition: transform var(--duration-fast);
  }

  .track:checked {
    background: var(--color-accent);
  }

  .track:checked + .thumb {
    transform: translateX(14px);
  }

  .locked,
  .switch:has(.track:disabled) {
    opacity: 0.75;
  }

  .locked .track,
  .track:disabled {
    cursor: not-allowed;
  }
</style>
