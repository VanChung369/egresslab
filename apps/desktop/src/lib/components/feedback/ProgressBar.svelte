<script lang="ts">
  let { value, label }: { value?: number; label: string } = $props();

  const percent = $derived(value === undefined ? undefined : Math.min(100, Math.max(0, value)));
</script>

<progress class="progress" max="100" value={percent} aria-label={label}></progress>

<style>
  .progress {
    display: block;
    width: 100%;
    height: 4px;
    border: 0;
    border-radius: 2px;
    background: var(--color-surface-sunken);
    color: var(--color-accent);
    appearance: none;
    overflow: hidden;
  }

  .progress::-webkit-progress-bar {
    border-radius: 2px;
    background: var(--color-surface-sunken);
  }

  .progress::-webkit-progress-value {
    border-radius: 2px;
    background: var(--color-accent);
    transition: width 0.3s;
  }

  .progress::-moz-progress-bar {
    border-radius: 2px;
    background: var(--color-accent);
  }

  .progress:indeterminate {
    background:
      linear-gradient(var(--color-accent), var(--color-accent)) no-repeat,
      var(--color-surface-sunken);
    background-size:
      35% 100%,
      auto;
    animation: indeterminate 1.2s ease-in-out infinite;
  }

  .progress:indeterminate::-webkit-progress-bar {
    background: transparent;
  }

  .progress:indeterminate::-moz-progress-bar {
    background: transparent;
  }
</style>
