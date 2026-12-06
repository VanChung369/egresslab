<script lang="ts">
  import Icon from '$lib/components/icons/Icon.svelte';
  import type { IconName } from '$lib/components/icons';
  import { t } from '$lib/i18n/index.svelte';

  export type CheckRowStatus = 'pass' | 'fail' | 'warn' | 'running' | 'pending' | 'skip';

  let {
    status,
    title,
    description,
    label
  }: {
    status: CheckRowStatus;
    title: string;
    description?: string;
    label?: string;
  } = $props();

  const meta: Record<CheckRowStatus, { icon: IconName; tone: string }> = {
    pass: { icon: 'check', tone: 'ok' },
    fail: { icon: 'close', tone: 'crit' },
    warn: { icon: 'alert-triangle', tone: 'warn' },
    running: { icon: 'loader', tone: 'accent' },
    pending: { icon: 'minus', tone: 'muted' },
    skip: { icon: 'minus', tone: 'muted' }
  };

  const current = $derived(meta[status]);
  const statusText = $derived(label ?? t(`check.status.${status}`));
</script>

<div class="check-row">
  <span class="check-icon {current.tone}">
    <Icon name={current.icon} size={14} spin={status === 'running'} />
  </span>
  <span class="copy">
    <strong class="title">{title}</strong>
    {#if description}
      <span class="desc text-secondary">{description}</span>
    {/if}
  </span>
  <span class="status text-caption {current.tone}">{statusText}</span>
</div>

<style>
  .check-row {
    display: grid;
    grid-template-columns: 26px minmax(0, 1fr) auto;
    gap: 12px;
    align-items: start;
    padding: 12px 0;
    border-bottom: 1px solid var(--color-border);
  }

  .check-row:last-child {
    border-bottom: 0;
  }

  .check-icon {
    display: grid;
    place-items: center;
    width: 26px;
    height: 26px;
    border-radius: 50%;
    border: 1.5px solid var(--color-border-strong);
    color: var(--color-text-muted);
  }

  .check-icon.ok {
    border-color: var(--color-success);
    color: var(--color-success);
  }

  .check-icon.crit {
    border-color: var(--color-critical);
    color: var(--color-critical);
  }

  .check-icon.warn {
    border-color: var(--color-warning);
    color: var(--color-warning);
  }

  .check-icon.accent {
    border-color: var(--color-accent);
    color: var(--color-accent);
  }

  .copy {
    display: flex;
    flex-direction: column;
    gap: 2px;
    min-width: 0;
  }

  .title {
    font-weight: 500;
  }

  .desc {
    font-size: 12.5px;
    line-height: 18px;
  }

  .status.ok {
    color: var(--color-success);
  }

  .status.crit {
    color: var(--color-critical);
  }

  .status.warn {
    color: var(--color-warning);
  }

  .status.accent {
    color: var(--color-accent);
  }

  .status.muted {
    color: var(--color-text-muted);
  }
</style>
