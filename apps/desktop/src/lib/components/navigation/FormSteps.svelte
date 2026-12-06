<script lang="ts" generics="T extends string">
  import Icon from '$lib/components/icons/Icon.svelte';

  let {
    overline,
    label,
    note,
    steps,
    current,
    onchange
  }: {
    overline?: string;
    label: string;
    note?: string;
    steps: readonly {
      value: T;
      label: string;
      description?: string;
      done?: boolean;
      failed?: boolean;
      disabled?: boolean;
    }[];
    current: T;
    onchange: (step: T) => void;
  } = $props();
</script>

<nav aria-label={label} class="rail">
  <div class="rail-head">
    {#if overline}
      <span class="text-overline">{overline}</span>
    {/if}
    <strong class="rail-title">{label}</strong>
  </div>
  {#each steps as step, index (step.value)}
    {@const isCurrent = current === step.value}
    {@const isFailed = Boolean(step.failed && !isCurrent)}
    {@const isDone = Boolean(step.done && !isCurrent && !isFailed)}
    <button
      type="button"
      class="step"
      class:current={isCurrent}
      class:done={isDone}
      class:failed={isFailed}
      aria-current={isCurrent ? 'step' : undefined}
      disabled={step.disabled}
      onclick={() => onchange(step.value)}
    >
      <span class="number" aria-hidden="true">
        {#if isFailed}
          <Icon name="close" size={12} />
        {:else if isDone}
          <Icon name="check" size={12} />
        {:else}
          {index + 1}
        {/if}
      </span>
      <span class="copy">
        <span class="step-label">{step.label}</span>
        {#if step.description}<span class="text-caption">{step.description}</span>{/if}
      </span>
    </button>
  {/each}
  {#if note}
    <div class="wiz-note">
      <span class="wiz-note-icon"><Icon name="lock" size={14} /></span>
      <span class="text-caption">{note}</span>
    </div>
  {/if}
</nav>

<style>
  .rail {
    display: flex;
    flex-direction: column;
    gap: 4px;
    height: 100%;
  }
  .rail-head {
    display: flex;
    flex-direction: column;
    gap: 2px;
    padding: 0 10px 14px;
  }
  .rail-title {
    font-size: 15px;
    font-weight: 600;
    line-height: 22px;
  }
  .step {
    display: flex;
    align-items: flex-start;
    gap: 10px;
    width: 100%;
    min-width: 0;
    padding: 9px 10px;
    border: 0;
    border-radius: 8px;
    background: transparent;
    color: var(--color-text-secondary);
    text-align: left;
    cursor: pointer;
  }
  .step:disabled {
    cursor: default;
    opacity: 0.6;
  }
  .step:not(:disabled):hover {
    color: var(--color-text);
  }
  .step.current {
    background: var(--color-surface);
    box-shadow: inset 0 0 0 1px var(--color-border-strong);
    color: var(--color-text);
  }
  .number {
    display: grid;
    flex: none;
    place-items: center;
    width: 22px;
    height: 22px;
    border: 1px solid var(--color-border-strong);
    border-radius: 50%;
    background: var(--color-surface);
    font-family: var(--font-mono);
    font-size: 11px;
  }
  .current .number {
    border-color: var(--color-accent);
    color: var(--color-accent);
  }
  .done .number {
    border-color: var(--color-success-border);
    color: var(--color-success);
    background: var(--color-success-background);
  }
  .failed .number {
    border-color: var(--color-critical-border);
    color: var(--color-critical);
    background: var(--color-critical-background);
  }
  .copy {
    display: flex;
    flex-direction: column;
    gap: 1px;
    min-width: 0;
  }
  .step-label {
    font-weight: 500;
  }
  .wiz-note {
    display: flex;
    gap: 8px;
    align-items: flex-start;
    margin-top: auto;
    padding: 10px;
    border-radius: 8px;
    background: var(--color-surface);
    border: 1px solid var(--color-border);
  }
  .wiz-note-icon {
    flex: none;
    display: inline-grid;
    margin-top: 1px;
    color: var(--color-accent);
  }
  @media (max-width: 820px) {
    .rail {
      display: flex;
      flex-direction: row;
      height: auto;
      overflow: auto;
    }
    .rail-head,
    .wiz-note,
    .copy > :global(.text-caption) {
      display: none;
    }
    .step {
      width: max-content;
      align-items: center;
      white-space: nowrap;
    }
  }
</style>
