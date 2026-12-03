<script lang="ts">
  import Icon from '$lib/components/icons/Icon.svelte';
  import type { IconName } from '$lib/components/icons';
  import Badge from '../status/Badge.svelte';
  import type { Tone } from '../tone';

  type Hop = {
    icon: IconName;
    label: string;
    value: string;
    mono?: boolean;
    link?: 'success' | 'warning' | 'critical' | 'neutral';
    status?: { tone: Tone; label: string; icon?: IconName; busy?: boolean };
  };

  let { hops, label }: { hops: readonly Hop[]; label: string } = $props();
</script>

<ol class="path" aria-label={label}>
  {#each hops as hop, index (index)}
    <li class="hop {hop.link ?? 'neutral'}">
      <span class="node"><Icon name={hop.icon} /></span>
      <span class="text">
        <span class="text-caption">{hop.label}</span>
        {#if hop.mono}
          <span class="text-code">{hop.value}</span>
        {:else}
          <strong>{hop.value}</strong>
        {/if}
      </span>
      {#if hop.status}
        <Badge tone={hop.status.tone} icon={hop.status.icon} busy={hop.status.busy}>
          {hop.status.label}
        </Badge>
      {/if}
    </li>
  {/each}
</ol>

<style>
  .path {
    display: flex;
    flex-direction: column;
    margin: 0;
    padding: 0;
    list-style: none;
  }

  .hop {
    position: relative;
    display: grid;
    grid-template-columns: 30px minmax(0, 1fr) auto;
    align-items: center;
    gap: 12px;
    min-height: 56px;
  }

  .hop::before {
    content: '';
    position: absolute;
    top: 0;
    bottom: 0;
    left: 14px;
    width: 2px;
    background: var(--color-border-strong);
  }

  .hop:first-child::before {
    top: 50%;
  }

  .hop:last-child::before {
    bottom: 50%;
  }

  .success::before {
    background: var(--color-success-border);
  }

  .warning::before {
    background: var(--color-warning-border);
  }

  .critical::before {
    background: repeating-linear-gradient(
      to bottom,
      var(--color-critical) 0 4px,
      transparent 4px 8px
    );
  }

  .node {
    position: relative;
    z-index: 1;
    display: grid;
    place-items: center;
    width: 30px;
    height: 30px;
    border-radius: 8px;
    border: 1px solid var(--color-border-strong);
    background: var(--color-surface);
    color: var(--color-text-secondary);
  }

  .text {
    display: flex;
    flex-direction: column;
    gap: 2px;
    min-width: 0;
  }

  strong {
    font-weight: 600;
  }
</style>
