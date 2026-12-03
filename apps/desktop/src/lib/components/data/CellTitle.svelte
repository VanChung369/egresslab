<script lang="ts">
  let { title, subtitle }: { title: string; subtitle?: string } = $props();
</script>

<span class="cell-title">
  <span class="title">{title}</span>
  {#if subtitle}
    <span class="text-caption">{subtitle}</span>
  {/if}
</span>

<style>
  .cell-title {
    display: flex;
    flex-direction: column;
    gap: 1px;
    min-width: 0;
  }

  .title {
    font-weight: 500;
    color: var(--color-text);
  }
</style>
