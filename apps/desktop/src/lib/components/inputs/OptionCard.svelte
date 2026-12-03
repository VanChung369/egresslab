<script lang="ts" generics="T extends string">
  import type { HTMLInputAttributes } from 'svelte/elements';

  type Props = Omit<HTMLInputAttributes, 'type' | 'value' | 'title'> & {
    group?: T;
    value: T;
    title: string;
    description?: string;
  };

  let { group = $bindable(), value, title, description, ...rest }: Props = $props();
</script>

<label class="option">
  <input {...rest} type="radio" class="radio" {value} bind:group />
  <span class="text">
    <span class="title">{title}</span>
    {#if description}
      <span class="text-caption">{description}</span>
    {/if}
  </span>
</label>

<style>
  .option {
    display: flex;
    align-items: flex-start;
    gap: 12px;
    width: 100%;
    padding: 12px 14px;
    border: 1px solid var(--color-border-strong);
    border-radius: var(--radius-node);
    background: var(--color-surface);
    color: var(--color-text);
    cursor: pointer;
    transition:
      border-color var(--duration-fast),
      background var(--duration-fast);
  }

  .option:hover {
    border-color: var(--color-text-muted);
  }

  .option:has(.radio:checked) {
    border-color: var(--color-accent);
    background: var(--color-accent-background);
  }

  .option:has(.radio:focus-visible) {
    box-shadow: var(--focus-ring);
  }

  .option:has(.radio:disabled) {
    opacity: 0.5;
    cursor: not-allowed;
  }

  .radio {
    flex: none;
    width: 16px;
    height: 16px;
    margin: 2px 0 0;
    border-radius: 50%;
    border: 1.5px solid var(--color-border-strong);
    background: transparent;
    appearance: none;
    cursor: inherit;
  }

  .radio:focus-visible {
    box-shadow: none;
  }

  .radio:checked {
    border-color: var(--color-accent);
    background: radial-gradient(circle, var(--color-accent) 0 4px, transparent 4.5px);
  }

  .text {
    display: flex;
    flex-direction: column;
    gap: 2px;
    min-width: 0;
  }

  .title {
    font-weight: 500;
  }
</style>
