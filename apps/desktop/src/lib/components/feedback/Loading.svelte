<script lang="ts">
  import Icon from '$lib/components/icons/Icon.svelte';
  import Skeleton from './Skeleton.svelte';

  // inline: one line for a banner's place; otherwise a block that stands in for the content.
  let {
    label,
    inline = false,
    lines = 2
  }: { label: string; inline?: boolean; lines?: number } = $props();
</script>

{#if inline}
  <p class="inline text-secondary" role="status">
    <Icon name="loader" size={14} spin />
    <span>{label}</span>
  </p>
{:else}
  <div class="block" role="status">
    <span class="head text-secondary">
      <Icon name="loader" size={16} spin />
      <span>{label}</span>
    </span>
    {#each { length: lines }, index (index)}
      <Skeleton width={index === 0 ? '40%' : index % 2 ? '100%' : '70%'} />
    {/each}
  </div>
{/if}

<style>
  .inline,
  .head {
    display: flex;
    align-items: center;
    gap: var(--space-sm);
    margin: 0;
    font-size: 13px;
  }

  .block {
    display: flex;
    flex-direction: column;
    gap: var(--space-md);
  }
</style>
