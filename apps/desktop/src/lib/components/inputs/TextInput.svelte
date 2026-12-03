<script lang="ts">
  import type { HTMLInputAttributes } from 'svelte/elements';

  type Props = Omit<HTMLInputAttributes, 'value'> & {
    value?: string | number | null;
    mono?: boolean;
    invalid?: boolean;
    leadingIcon?: boolean;
  };

  let {
    value = $bindable(''),
    mono = false,
    invalid = false,
    leadingIcon = false,
    type = 'text',
    ...rest
  }: Props = $props();
</script>

<input
  {...rest}
  {type}
  bind:value
  class="input"
  class:mono
  class:invalid
  class:leading-icon={leadingIcon}
  aria-invalid={invalid || undefined}
/>

<style>
  .input {
    height: 32px;
    width: 100%;
    padding: 0 10px;
    border-radius: var(--radius-control);
    border: 1px solid var(--color-border-strong);
    background: var(--color-surface-sunken);
    color: var(--color-text);
    font-size: 13px;
    transition: border-color var(--duration-fast);
  }

  .input::placeholder {
    color: var(--color-text-muted);
  }

  .input:hover {
    border-color: var(--color-text-muted);
  }

  .input:focus,
  .input:focus-visible {
    border-color: var(--color-accent);
    box-shadow: 0 0 0 3px var(--color-accent-background);
  }

  .mono {
    font-family: var(--font-mono);
    font-size: 12.5px;
    font-variant-ligatures: none;
  }

  .invalid {
    border-color: var(--color-critical);
  }

  .leading-icon {
    padding-left: 32px;
  }

  .input:disabled {
    opacity: 0.6;
    cursor: not-allowed;
  }
</style>
