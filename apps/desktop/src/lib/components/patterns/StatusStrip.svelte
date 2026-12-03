<script lang="ts">
  import type { Tone } from '../tone';

  let { segments, label }: { segments: readonly { tone: Tone; name: string }[]; label: string } =
    $props();
</script>

<span class="strip" role="img" aria-label={label}>
  {#each segments as segment, index (index)}
    <span class={segment.tone} title={segment.name}></span>
  {/each}
</span>

<style>
  .strip {
    display: flex;
    gap: 2px;
    height: 6px;
    margin-top: 8px;
  }

  span span {
    flex: 1 1 0;
    min-width: 4px;
    border-radius: 2px;
    background: var(--color-border-strong);
  }

  .success {
    background: var(--color-success);
  }

  .warning {
    background: var(--color-warning);
  }

  .critical {
    background: var(--color-critical);
  }

  .accent {
    background: var(--color-accent);
  }

  .info {
    background: var(--color-info);
  }
</style>
