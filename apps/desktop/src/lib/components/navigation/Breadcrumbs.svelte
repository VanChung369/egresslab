<script lang="ts">
  import Icon from '$lib/components/icons/Icon.svelte';
  import { t } from '$lib/i18n/index.svelte';

  type Crumb = { label: string; href?: string };

  let { items }: { items: readonly Crumb[] } = $props();
</script>

<nav class="breadcrumbs" aria-label={t('nav.breadcrumbs')}>
  <ol>
    {#each items as item, index (index)}
      <li>
        {#if index > 0}
          <span class="separator"><Icon name="chevron-right" size={14} /></span>
        {/if}
        {#if index === items.length - 1}
          <span class="current" aria-current="page">{item.label}</span>
        {:else if item.href}
          <a href={item.href}>{item.label}</a>
        {:else}
          <span>{item.label}</span>
        {/if}
      </li>
    {/each}
  </ol>
</nav>

<style>
  .breadcrumbs {
    min-width: 0;
  }

  ol {
    display: flex;
    align-items: center;
    gap: 6px;
    margin: 0;
    padding: 0;
    list-style: none;
    font-size: 13px;
    color: var(--color-text-secondary);
  }

  li {
    display: flex;
    align-items: center;
    gap: 6px;
    min-width: 0;
  }

  .separator {
    display: inline-grid;
    color: var(--color-text-muted);
  }

  a {
    color: inherit;
  }

  .current {
    color: var(--color-text);
    font-size: 14px;
    font-weight: 600;
  }
</style>
