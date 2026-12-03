<script lang="ts">
  import type { Snippet } from 'svelte';
  import Icon from '$lib/components/icons/Icon.svelte';
  import type { IconName } from '$lib/components/icons';

  let {
    icon = 'box',
    title,
    description,
    actions
  }: { icon?: IconName; title: string; description?: string; actions?: Snippet } = $props();
</script>

<div class="empty">
  <span class="icon">
    <Icon name={icon} size={20} />
  </span>
  <strong class="text-card-title">{title}</strong>
  {#if description}
    <p class="text-secondary">{description}</p>
  {/if}
  {#if actions}
    <div class="actions">{@render actions()}</div>
  {/if}
</div>

<style>
  .empty {
    display: flex;
    flex-direction: column;
    align-items: center;
    gap: 10px;
    padding: 56px 24px;
    text-align: center;
  }

  .icon {
    display: grid;
    place-items: center;
    width: 48px;
    height: 48px;
    margin-bottom: 4px;
    border-radius: var(--radius-card);
    border: 1px dashed var(--color-border-strong);
    background: var(--color-surface-raised);
    color: var(--color-text-secondary);
  }

  p {
    max-width: 420px;
  }

  .actions {
    display: flex;
    flex-wrap: wrap;
    justify-content: center;
    gap: 8px;
    margin-top: 4px;
  }
</style>
