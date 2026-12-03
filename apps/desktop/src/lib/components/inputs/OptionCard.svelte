<script lang="ts">
  import type { HTMLButtonAttributes } from 'svelte/elements';

  type Props = Omit<HTMLButtonAttributes, 'role'> & {
    selected?: boolean;
    title: string;
    description?: string;
  };

  let { selected = false, title, description, type = 'button', ...rest }: Props = $props();
</script>

<button {...rest} {type} role="radio" class="option" class:on={selected} aria-checked={selected}>
  <span class="dot" class:on={selected}></span>
  <span class="text">
    <span class="title">{title}</span>
    {#if description}
      <span class="text-caption">{description}</span>
    {/if}
  </span>
</button>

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
    text-align: left;
    cursor: pointer;
    transition:
      border-color var(--duration-fast),
      background var(--duration-fast);
  }

  .option:hover {
    border-color: var(--color-text-muted);
  }

  .option.on {
    border-color: var(--color-accent);
    background: var(--color-accent-background);
  }

  .option:disabled {
    opacity: 0.5;
    cursor: not-allowed;
  }

  .dot {
    flex: none;
    display: grid;
    place-items: center;
    width: 16px;
    height: 16px;
    margin-top: 2px;
    border-radius: 50%;
    border: 1.5px solid var(--color-border-strong);
  }

  .dot.on {
    border-color: var(--color-accent);
  }

  .dot.on::after {
    content: '';
    width: 8px;
    height: 8px;
    border-radius: 50%;
    background: var(--color-accent);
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
