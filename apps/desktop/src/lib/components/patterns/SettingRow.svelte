<script lang="ts">
  import type { Snippet } from 'svelte';
  import Icon from '$lib/components/icons/Icon.svelte';

  let {
    title,
    description,
    boxed = false,
    lockLabel,
    control
  }: {
    title: string;
    description?: string;
    boxed?: boolean;
    lockLabel?: string;
    control?: Snippet;
  } = $props();
</script>

<div class="set-row" class:boxed>
  <div class="copy">
    <strong class="title">{title}</strong>
    {#if description}
      <span class="text-caption">{description}</span>
    {/if}
  </div>
  <div class="end">
    {#if lockLabel}
      <span class="lock-pill">
        <Icon name="lock" size={12} />
        {lockLabel}
      </span>
    {/if}
    {#if control}
      {@render control()}
    {/if}
  </div>
</div>

<style>
  .set-row {
    display: flex;
    align-items: center;
    justify-content: space-between;
    gap: 24px;
    padding: 14px 0;
    border-bottom: 1px solid var(--color-border);
  }

  .set-row:last-child {
    border-bottom: 0;
  }

  .set-row.boxed {
    padding: 12px 14px;
    border: 1px solid var(--color-border);
    border-radius: 10px;
  }

  .copy {
    display: flex;
    flex-direction: column;
    gap: 2px;
    min-width: 0;
  }

  .title {
    font-size: 13px;
    font-weight: 600;
  }

  .end {
    display: flex;
    flex: none;
    align-items: center;
    gap: 8px;
  }

  .lock-pill {
    display: inline-flex;
    align-items: center;
    gap: 4px;
    height: 20px;
    padding: 0 6px;
    border-radius: 5px;
    background: var(--color-surface-raised);
    border: 1px solid var(--color-border-strong);
    color: var(--color-text-secondary);
    font-size: 11.5px;
    font-weight: 500;
    white-space: nowrap;
  }

  @media (max-width: 680px) {
    .set-row {
      flex-wrap: wrap;
      gap: 12px;
    }
  }
</style>
