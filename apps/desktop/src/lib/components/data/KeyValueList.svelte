<script lang="ts">
  // Key: when labels may repeat, such as names shown beside fixed labels.
  type Item = { key?: string; label: string; value: string; mono?: boolean };

  let { items }: { items: readonly Item[] } = $props();
</script>

<dl class="key-values">
  {#each items as item, index (item.key ?? index)}
    <div class="kv-row">
      <dt>{item.label}</dt>
      <dd class:text-code={item.mono}>{item.value}</dd>
    </div>
  {/each}
</dl>

<style>
  .key-values {
    display: flex;
    flex-direction: column;
    margin: 0;
    font-size: 13px;
  }

  .kv-row {
    display: grid;
    grid-template-columns: minmax(110px, 36%) minmax(0, 1fr);
    gap: 16px;
    align-items: baseline;
    padding: 7px 0;
    border-bottom: 1px dashed var(--color-border);
  }

  .kv-row:last-child {
    border-bottom: 0;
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
