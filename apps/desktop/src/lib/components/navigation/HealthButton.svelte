<script lang="ts">
  import StatusDot from '../status/StatusDot.svelte';
  import type { Tone } from '../tone';

  let { tone, label, onclick }: { tone: Tone; label: string; onclick?: () => void } = $props();
</script>

<button type="button" class="health" {onclick}>
  <StatusDot {tone} />
  {label}
</button>

<style>
  .health {
    display: flex;
    align-items: center;
    gap: 8px;
    height: 34px;
    padding: 0 10px;
    border-radius: 8px;
    border: 1px solid var(--color-border);
    background: var(--color-surface);
    color: var(--color-text);
    font-size: 12px;
    font-weight: 500;
    cursor: pointer;
  }

  .health:hover {
    border-color: var(--color-border-strong);
  }
</style>
