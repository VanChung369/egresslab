<script lang="ts">
  // Key: when labels may repeat, such as names shown beside fixed labels.
  type Item = { key?: string; label: string; value: string; mono?: boolean };

  let { items }: { items: readonly Item[] } = $props();
</script>

<dl class="key-values">
  {#each items as item, index (item.key ?? index)}
    <dt>{item.label}</dt>
    <dd class:text-code={item.mono}>{item.value}</dd>
  {/each}
</dl>

<style>
  .key-values {
    display: grid;
    grid-template-columns: minmax(120px, 34%) minmax(0, 1fr);
    gap: 9px 16px;
    align-items: baseline;
    margin: 0;
    font-size: 13px;
  }

  dt {
    color: var(--color-text-secondary);
  }

  dd {
    margin: 0;
    min-width: 0;
    overflow-wrap: anywhere;
  }
</style>
