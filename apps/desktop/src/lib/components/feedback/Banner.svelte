<script lang="ts">
  import type { Snippet } from 'svelte';
  import Icon from '$lib/components/icons/Icon.svelte';
  import type { IconName } from '$lib/components/icons';
  import { toneIcon, type Tone } from '../tone';

  let {
    tone = 'info',
    title,
    icon,
    children,
    actions
  }: {
    tone?: Tone;
    title: string;
    icon?: IconName;
    children?: Snippet;
    actions?: Snippet;
  } = $props();

  const urgent = $derived(tone === 'critical' || tone === 'warning');
</script>

<div class="banner {tone}" role={urgent ? 'alert' : 'status'}>
  <span class="icon">
    <Icon name={icon ?? toneIcon[tone]} size={18} />
  </span>
  <div class="content">
    <strong class="title">{title}</strong>
    {#if children}
      <div class="body">{@render children()}</div>
    {/if}
    {#if actions}
      <div class="actions">{@render actions()}</div>
    {/if}
  </div>
</div>

<style>
  .banner {
    display: flex;
    align-items: flex-start;
    gap: 12px;
    padding: 12px 14px;
    border-radius: var(--radius-node);
    border: 1px solid var(--color-border-strong);
    background: var(--color-surface);
    color: var(--color-text);
  }

  .icon {
    margin-top: 1px;
    color: var(--color-text-secondary);
  }

  .success {
    background: var(--color-success-background);
    border-color: var(--color-success-border);
  }

  .success .icon {
    color: var(--color-success);
  }

  .warning {
    background: var(--color-warning-background);
    border-color: var(--color-warning-border);
  }

  .warning .icon {
    color: var(--color-warning);
  }

  .critical {
    background: var(--color-critical-background);
    border-color: var(--color-critical-border);
  }

  .critical .icon {
    color: var(--color-critical);
  }

  .info {
    background: var(--color-info-background);
    border-color: var(--color-info-border);
  }

  .info .icon {
    color: var(--color-info);
  }

  .accent {
    background: var(--color-accent-background);
    border-color: var(--color-accent-border);
  }

  .accent .icon {
    color: var(--color-accent);
  }

  .content {
    display: flex;
    flex-direction: column;
    gap: 6px;
    flex: 1 1 auto;
    min-width: 0;
  }

  .title {
    font-size: 13px;
    font-weight: 600;
  }

  .body {
    color: var(--color-text-secondary);
    font-size: 13px;
  }

  .actions {
    display: flex;
    flex-wrap: wrap;
    align-items: center;
    gap: 8px;
  }
</style>
