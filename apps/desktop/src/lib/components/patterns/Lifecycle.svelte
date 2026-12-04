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
      <span class="text-caption">{step.label}</span>
    </li>
  {/each}
</ol>

<style>
  .lifecycle {
    display: flex;
    align-items: flex-start;
    margin: 0;
    padding: 0;
    list-style: none;
  }

  .step {
    position: relative;
    display: flex;
    flex-direction: column;
    align-items: center;
    gap: 6px;
    flex: 1 1 0;
    min-width: 0;
    text-align: center;
  }

  .step::before {
    content: '';
    position: absolute;
    top: 11px;
    left: calc(-50% + 18px);
    right: calc(50% + 18px);
    height: 2px;
    background: var(--color-border-strong);
  }

  .step:first-child::before {
    display: none;
  }

  .done::before,
  .current::before {
    background: var(--color-success-border);
  }

  .failed::before {
    background: var(--color-critical-border);
  }

  .dot {
    position: relative;
    z-index: 1;
    display: grid;
    place-items: center;
    width: 24px;
    height: 24px;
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

  .current .dot {
    border-color: var(--color-accent);
    color: var(--color-accent);
    box-shadow: 0 0 0 4px var(--color-accent-background);
  }

  .failed .dot {
    border-color: var(--color-critical);
    background: var(--color-critical-background);
    color: var(--color-critical);
  }
</style>
