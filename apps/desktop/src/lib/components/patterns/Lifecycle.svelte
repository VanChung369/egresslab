<script lang="ts">
  import Icon from '$lib/components/icons/Icon.svelte';
  import type { IconName } from '$lib/components/icons';
  import { lifecycleState, type LifecycleState } from './lifecycle';

  let {
    steps,
    label
  }: { steps: readonly { label: string; state: LifecycleState }[]; label: string } = $props();

  const stateIcon: Record<LifecycleState, IconName | undefined> = {
    [lifecycleState.done]: 'check',
    [lifecycleState.current]: 'loader',
    [lifecycleState.failed]: 'close',
    [lifecycleState.pending]: undefined
  };
</script>

<ol class="lifecycle" aria-label={label}>
  {#each steps as step, index (index)}
    <li
      class="step {step.state}"
      aria-current={step.state === lifecycleState.current ? 'step' : undefined}
    >
      <span class="dot">
        {#if stateIcon[step.state]}
          <Icon
            name={stateIcon[step.state]!}
            size={12}
            spin={step.state === lifecycleState.current}
          />
        {/if}
      </span>
      <span class="label text-caption">{step.label}</span>
      {#if index < steps.length - 1}
        <span class="track" aria-hidden="true"></span>
      {/if}
    </li>
  {/each}
</ol>

<style>
  .lifecycle {
    display: flex;
    align-items: center;
    width: 100%;
    margin: 0;
    padding: 0;
    list-style: none;
    overflow-x: auto;
  }

  .step {
    display: flex;
    align-items: center;
    gap: 7px;
    flex: 1 1 auto;
    min-width: 0;
  }

  .step:last-child {
    flex: 0 0 auto;
  }

  .label {
    white-space: nowrap;
  }

  .track {
    flex: 1 1 12px;
    min-width: 10px;
    height: 2px;
    margin-inline: 4px 10px;
    border-radius: 2px;
    background: var(--color-border-strong);
  }

  .done .track,
  .current .track {
    background: var(--color-success-border);
  }

  .failed .track {
    background: var(--color-critical-border);
  }

  .dot {
    flex: none;
    display: grid;
    place-items: center;
    width: 22px;
    height: 22px;
    border-radius: 50%;
    border: 1.5px solid var(--color-border-strong);
    background: var(--color-surface);
    color: var(--color-text-muted);
  }

  .done .dot {
    border-color: var(--color-success);
    background: var(--color-success-background);
    color: var(--color-success);
  }

  .done .label {
    color: var(--color-text-secondary);
  }

  .current .dot {
    border-color: var(--color-accent);
    color: var(--color-accent);
    box-shadow: 0 0 0 3px var(--color-accent-background);
  }

  .current .label {
    color: var(--color-text);
    font-weight: 500;
  }

  .failed .dot {
    border-color: var(--color-critical);
    background: var(--color-critical-background);
    color: var(--color-critical);
  }
</style>
