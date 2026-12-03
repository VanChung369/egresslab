<script lang="ts">
  import type { HTMLTextareaAttributes } from 'svelte/elements';

  type Props = Omit<HTMLTextareaAttributes, 'value'> & {
    value?: string | null;
    invalid?: boolean;
  };

  let { value = $bindable(''), invalid = false, rows = 6, ...rest }: Props = $props();
</script>

<textarea
  {...rest}
  {rows}
  bind:value
  class="textarea"
  class:invalid
  aria-invalid={invalid || undefined}
  spellcheck="false"
></textarea>

<style>
  .textarea {
    width: 100%;
    padding: 10px;
    border-radius: var(--radius-control);
    border: 1px solid var(--color-border-strong);
    background: var(--color-surface-sunken);
    color: var(--color-text);
    font-family: var(--font-mono);
    font-size: 12px;
    line-height: 19px;
    font-variant-ligatures: none;
    resize: vertical;
    transition: border-color var(--duration-fast);
  }

  .textarea::placeholder {
    color: var(--color-text-muted);
  }

  .textarea:focus,
  .textarea:focus-visible {
    border-color: var(--color-accent);
    box-shadow: 0 0 0 3px var(--color-accent-background);
  }

  .invalid {
    border-color: var(--color-critical);
  }

  .textarea:disabled {
    opacity: 0.6;
    cursor: not-allowed;
  }
</style>
