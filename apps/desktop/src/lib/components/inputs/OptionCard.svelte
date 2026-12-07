<script lang="ts" generics="T extends string">
  import type { Snippet } from 'svelte';
  import type { HTMLInputAttributes } from 'svelte/elements';
  import type { Tone } from '../tone';

  type Props = Omit<HTMLInputAttributes, 'type' | 'value' | 'title' | 'onclick'> & {
    group?: T;
    value: T;
    title: string;
    description?: string;
    meta?: string;
    note?: string;
    noteTone?: Tone;
    align?: 'top' | 'center';
    checked?: boolean;
    trailing?: Snippet;
    onclick?: () => void;
  };

  let {
    group = $bindable(),
    value,
    title,
    description,
    meta,
    note,
    noteTone = 'neutral',
    align = 'top',
    checked,
    trailing,
    onclick,
    ...rest
  }: Props = $props();
</script>

{#if onclick && group === undefined}
  <button
    type="button"
    class="option button-mode"
    class:center={align === 'center'}
    class:is-on={checked}
    disabled={rest.disabled}
    aria-pressed={checked}
    {onclick}
  >
    <span class="radio-dot" aria-hidden="true"></span>
    <span class="text">
      <span class="title">{title}</span>
      {#if description}
        <span class="text-caption">{description}</span>
      {/if}
      {#if meta}
        <span class="text-code-small text-secondary">{meta}</span>
      {/if}
      {#if note}
        <span class="text-caption note-{noteTone}">{note}</span>
      {/if}
    </span>
    {#if trailing}
      <span class="trailing">{@render trailing()}</span>
    {/if}
  </button>
{:else}
  <label class="option" class:center={align === 'center'}>
    {#if checked === undefined}
      <input {...rest} type="radio" class="radio" {value} bind:group />
    {:else}
      <input {...rest} type="radio" class="radio" {value} {checked} />
    {/if}
    <span class="text">
      <span class="title">{title}</span>
      {#if description}
        <span class="text-caption">{description}</span>
      {/if}
      {#if meta}
        <span class="text-code-small text-secondary">{meta}</span>
      {/if}
      {#if note}
        <span class="text-caption note-{noteTone}">{note}</span>
      {/if}
    </span>
    {#if trailing}
      <span class="trailing">{@render trailing()}</span>
    {/if}
  </label>
{/if}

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

  .option.center {
    align-items: center;
  }

  .option:hover:not(:disabled) {
    border-color: var(--color-text-muted);
  }

  .option:has(.radio:checked),
  .option.is-on {
    border-color: var(--color-accent);
    background: var(--color-accent-background);
  }

  .option:has(.radio:focus-visible) {
    box-shadow: var(--focus-ring);
  }

  .option:has(.radio:disabled),
  .option:disabled {
    opacity: 0.5;
    cursor: not-allowed;
  }

  .radio,
  .radio-dot {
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

  .option.center .radio,
  .option.center .radio-dot {
    margin-top: 0;
  }

  .radio:focus-visible {
    box-shadow: none;
  }

  .radio:checked,
  .is-on .radio-dot {
    border-color: var(--color-accent);
    background: radial-gradient(circle, var(--color-accent) 0 4px, transparent 4.5px);
  }

  .text {
    display: flex;
    flex: 1 1 auto;
    flex-direction: column;
    gap: 2px;
    min-width: 0;
  }

  .title {
    font-weight: 500;
  }

  .trailing {
    flex: none;
    margin-left: auto;
  }

  .note-success {
    color: var(--color-success);
  }
  .note-warning {
    color: var(--color-warning);
  }
  .note-critical {
    color: var(--color-critical);
  }
  .note-accent {
    color: var(--color-accent);
  }
  .note-info {
    color: var(--color-info);
  }
  .note-neutral {
    color: var(--color-text-muted);
  }
</style>
