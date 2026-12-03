<script lang="ts">
  import type { Snippet } from 'svelte';
  import Icon from '$lib/components/icons/Icon.svelte';
  import type { IconName } from '$lib/components/icons';
  import { toneIcon, type Tone } from '../tone';

  let {
    tone = 'neutral',
    icon,
    busy = false,
    children
  }: { tone?: Tone; icon?: IconName; busy?: boolean; children: Snippet } = $props();
</script>

<span class="badge {tone}">
  <Icon name={busy ? 'loader' : (icon ?? toneIcon[tone])} size={13} spin={busy} />
  {@render children()}
</span>

<style>
  .badge {
    display: inline-flex;
    align-items: center;
    gap: 5px;
    height: 22px;
    padding: 0 8px 0 6px;
    border-radius: 6px;
    border: 1px solid transparent;
    font-size: 12px;
    font-weight: 500;
    line-height: 1;
    white-space: nowrap;
  }

  .success {
    color: var(--color-success);
    background: var(--color-success-background);
    border-color: var(--color-success-border);
  }

  .warning {
    color: var(--color-warning);
    background: var(--color-warning-background);
    border-color: var(--color-warning-border);
  }

  .critical {
    color: var(--color-critical);
    background: var(--color-critical-background);
    border-color: var(--color-critical-border);
  }

  .info {
    color: var(--color-info);
    background: var(--color-info-background);
    border-color: var(--color-info-border);
  }

  .accent {
    color: var(--color-accent);
    background: var(--color-accent-background);
    border-color: var(--color-accent-border);
  }

  .neutral {
    color: var(--color-text-secondary);
    background: var(--color-neutral-background);
    border-color: var(--color-border-strong);
  }
</style>
