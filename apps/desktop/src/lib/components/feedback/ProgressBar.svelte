<script lang="ts">
  let { value, label }: { value?: number; label: string } = $props();

  const percent = $derived(value === undefined ? undefined : Math.min(100, Math.max(0, value)));
</script>

<div
  class="progress"
  class:indeterminate={percent === undefined}
  role="progressbar"
  aria-label={label}
  aria-valuemin={0}
  aria-valuemax={100}
  aria-valuenow={percent}
>
  <span style:width={percent === undefined ? undefined : `${percent}%`}></span>
</div>

<style>
  .progress {
    position: relative;
    height: 4px;
    overflow: hidden;
    border-radius: 2px;
    background: var(--color-surface-sunken);
  }

  span {
    position: absolute;
    top: 0;
    bottom: 0;
    left: 0;
    border-radius: 2px;
    background: var(--color-accent);
    transition: width 0.3s;
  }

  .indeterminate span {
    width: 35%;
    animation: indeterminate 1.2s ease-in-out infinite;
  }
</style>
