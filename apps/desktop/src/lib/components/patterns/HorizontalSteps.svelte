<script lang="ts">
  import Icon from '$lib/components/icons/Icon.svelte';

  export type HorizontalStep = {
    label: string;
    state: 'done' | 'current' | 'pending';
  };

  let { steps, label }: { steps: readonly HorizontalStep[]; label?: string } = $props();
</script>

<div class="hsteps" role="list" aria-label={label}>
  {#each steps as step, index (index)}
    <span
      class="hstep"
      class:done={step.state === 'done'}
      class:current={step.state === 'current'}
      role="listitem"
      aria-current={step.state === 'current' ? 'step' : undefined}
    >
      <span class="num" aria-hidden="true">
        {#if step.state === 'done'}
          <Icon name="check" size={12} />
        {:else}
          {index + 1}
        {/if}
      </span>
      <span>{step.label}</span>
    </span>
    {#if index < steps.length - 1}
      <span class="sep" aria-hidden="true"></span>
    {/if}
  {/each}
</div>

<style>
  .hsteps {
    display: flex;
    align-items: center;
    gap: 8px;
    flex-wrap: wrap;
  }

  .hstep {
    display: inline-flex;
    align-items: center;
    gap: 8px;
    color: var(--color-text-muted);
    font-size: 12.5px;
    font-weight: 500;
    white-space: nowrap;
  }

  .hstep.current {
    color: var(--color-text);
  }

  .hstep.done {
    color: var(--color-text-secondary);
  }

  .num {
    display: grid;
    place-items: center;
    width: 22px;
    height: 22px;
    border-radius: 50%;
    border: 1px solid var(--color-border-strong);
    background: var(--color-surface);
    font-family: var(--font-mono);
    font-size: 11px;
  }

  .current .num {
    border-color: var(--color-accent);
    color: var(--color-accent);
  }

  .done .num {
    background: var(--color-success-background);
    border-color: var(--color-success-border);
    color: var(--color-success);
  }

  .sep {
    flex: 1 1 20px;
    height: 1px;
    min-width: 14px;
    background: var(--color-border-strong);
  }
</style>
