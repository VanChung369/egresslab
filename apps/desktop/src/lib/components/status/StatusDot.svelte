<script lang="ts">
  import type { Tone } from '../tone';

  let { tone = 'neutral', pulse = false }: { tone?: Tone; pulse?: boolean } = $props();
</script>

<span class="dot {tone}" class:pulse aria-hidden="true"></span>

<style>
  .dot {
    flex: none;
    width: 8px;
    height: 8px;
    border-radius: 50%;
    background: currentColor;
  }

  .success {
    color: var(--color-success);
  }

  .warning {
    color: var(--color-warning);
  }

  .critical {
    color: var(--color-critical);
  }

  .info {
    color: var(--color-info);
  }

  .accent {
    color: var(--color-accent);
  }

  .neutral {
    color: var(--color-text-muted);
  }

  .pulse {
    animation: pulse 1.6s ease-in-out infinite;
  }
</style>
