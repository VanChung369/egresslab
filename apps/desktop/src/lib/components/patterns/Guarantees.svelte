<script lang="ts">
  import Icon from '$lib/components/icons/Icon.svelte';
  import type { IconName } from '$lib/components/icons';
  import { toneIcon, type Tone } from '../tone';

  type Guarantee = { label: string; value: string; detail?: string; tone: Tone; icon?: IconName };

  let { items }: { items: readonly Guarantee[] } = $props();
</script>

<dl class="guarantees" style:--columns={items.length}>
  {#each items as item (item.label)}
    <div class="cell">
      <dt class="text-caption">{item.label}</dt>
      <dd class="value {item.tone}">
        <Icon name={item.icon ?? toneIcon[item.tone]} size={14} />
        <span class="text">{item.value}</span>
      </dd>
      {#if item.detail}
        <dd class="text-caption">{item.detail}</dd>
      {/if}
    </div>
  {/each}
</dl>

<style>
  .guarantees {
    display: grid;
    grid-template-columns: repeat(var(--columns, 4), minmax(0, 1fr));
    gap: 1px;
    margin: 0;
    overflow: hidden;
    border-radius: 9px;
    border: 1px solid var(--color-border);
    background: var(--color-border);
  }

  .cell {
    display: flex;
    flex-direction: column;
    gap: 4px;
    min-width: 0;
    padding: 10px 12px;
    background: var(--color-surface);
  }

  dd {
    margin: 0;
  }

  .value {
    display: flex;
    align-items: center;
    gap: 6px;
    font-size: 12.5px;
    font-weight: 500;
  }

  .text {
    color: var(--color-text);
    overflow: hidden;
    text-overflow: ellipsis;
    white-space: nowrap;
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

  @media (max-width: 1100px) {
    .guarantees {
      grid-template-columns: repeat(2, minmax(0, 1fr));
    }

    .cell:last-child:nth-child(odd) {
      grid-column: 1 / -1;
    }
  }
</style>
