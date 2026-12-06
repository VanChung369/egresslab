<script lang="ts">
  import type { Snippet } from 'svelte';

  let {
    title,
    count,
    tone,
    oncontextmenu,
    plainHeader = false,
    flush = false,
    header,
    actions,
    footer,
    children
  }: {
    title?: string;
    count?: number;
    tone?: 'critical';
    oncontextmenu?: (event: MouseEvent) => void;
    plainHeader?: boolean;
    flush?: boolean;
    header?: Snippet;
    actions?: Snippet;
    footer?: Snippet;
    children: Snippet;
  } = $props();

  const id = $props.id();
</script>

<section
  class="card"
  {oncontextmenu}
  class:critical={tone === 'critical'}
  aria-labelledby={title && !header ? `${id}-title` : undefined}
>
  {#if title || header || actions}
    <header class="card-header" class:plain={plainHeader}>
      {#if header}
        {@render header()}
      {:else if title}
        <h2 class="card-title" id="{id}-title">
          {title}
          {#if count !== undefined}
            <span class="count">{count}</span>
          {/if}
        </h2>
      {/if}
      {#if actions}
        <div class="actions">{@render actions()}</div>
      {/if}
    </header>
  {/if}
  <div class="card-body" class:flush>
    {@render children()}
  </div>
  {#if footer}
    <footer class="card-footer">{@render footer()}</footer>
  {/if}
</section>

<style>
  .card {
    display: flex;
    flex-direction: column;
    min-width: 0;
    border-radius: var(--radius-card);
    border: 1px solid var(--color-border);
    background: var(--color-surface);
  }

  .card-header {
    display: flex;
    flex-wrap: wrap;
    align-items: center;
    gap: 10px;
    min-height: 52px;
    padding: 14px 16px;
    border-bottom: 1px solid var(--color-border);
  }

  .card-header:global(:has(> [role='tablist'])) {
    min-height: 0;
    padding: 4px 6px 0;
    align-items: flex-end;
  }

  .card-header:global(:has(> [role='tablist'])) > :global([role='tablist']) {
    flex: 1 1 auto;
    box-shadow: none;
  }

  .card-header:global(:has(> [role='tablist'])) .actions {
    padding: 0 10px 6px 0;
  }

  .critical {
    border-color: var(--color-critical-border);
  }

  .plain {
    border-bottom: 0;
    padding-bottom: 4px;
  }

  .card-title {
    display: flex;
    align-items: baseline;
    gap: 8px;
    font: var(--type-card-title);
    letter-spacing: normal;
  }

  .count {
    font-family: var(--font-mono);
    font-size: 12px;
    font-weight: 400;
    color: var(--color-text-muted);
  }

  .actions {
    display: flex;
    flex-wrap: wrap;
    align-items: center;
    gap: 8px;
    margin-left: auto;
  }

  .card-body {
    flex: 1 1 auto;
    padding: 16px;
  }

  .flush {
    padding: 0;
  }

  .card-footer {
    display: flex;
    align-items: center;
    gap: 8px;
    padding: 10px 16px;
    border-top: 1px solid var(--color-border);
  }
</style>
