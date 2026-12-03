<script lang="ts">
  import type { LifecycleState } from './lifecycle';

  let { stages, label }: { stages: readonly LifecycleState[]; label: string } = $props();
</script>

<span class="stages" role="img" aria-label={label}>
  {#each stages as stage, index (index)}
    <span class={stage}></span>
  {/each}
</span>

<style>
  .stages {
    display: flex;
    gap: 2px;
    width: 100px;
  }

  span span {
    flex: 1 1 0;
    height: 4px;
    border-radius: 2px;
    background: var(--color-border-strong);
  }

  .done {
    background: var(--color-success);
  }

  .current {
    background: var(--color-accent);
    animation: pulse 1.2s ease-in-out infinite;
  }

  .failed {
    background: var(--color-critical);
  }
</style>
