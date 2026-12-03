<script lang="ts">
  import type { Snippet } from 'svelte';
  import Icon from '$lib/components/icons/Icon.svelte';
  import { t } from '$lib/i18n/index.svelte';

  let { children, footer }: { children: Snippet; footer?: Snippet } = $props();
</script>

<div class="sidebar">
  <div class="brand">
    <span class="mark">
      <Icon name="egresslab-logo" />
    </span>
    <span class="brand-text">
      <span class="name">EgressLab</span>
      <span class="text-caption">{t('app.tagline')}</span>
    </span>
  </div>
  <nav class="nav" aria-label={t('nav.main')}>
    {@render children()}
  </nav>
  {#if footer}
    <div class="footer">{@render footer()}</div>
  {/if}
</div>

<style>
  .sidebar {
    display: flex;
    flex-direction: column;
    flex: 0 0 var(--layout-sidebar-width);
    width: var(--layout-sidebar-width);
    min-height: 0;
    border-right: 1px solid var(--color-border);
    background: var(--color-sidebar);
  }

  .brand {
    display: flex;
    align-items: center;
    gap: 10px;
    padding: 16px 16px 12px;
  }

  .mark {
    flex: none;
    display: grid;
    place-items: center;
    width: 28px;
    height: 28px;
    border-radius: 8px;
    border: 1px solid var(--color-border-strong);
    background: var(--color-surface-raised);
    color: var(--color-accent);
  }

  .brand-text {
    display: flex;
    flex-direction: column;
    min-width: 0;
  }

  .name {
    font-size: 15px;
    font-weight: 650;
    line-height: 18px;
    letter-spacing: -0.01em;
  }

  .nav {
    display: flex;
    flex-direction: column;
    gap: 1px;
    flex: 1 1 auto;
    min-height: 0;
    overflow: auto;
    padding: 4px 12px;
  }

  .footer {
    display: flex;
    flex-direction: column;
    gap: 1px;
    padding: 8px 12px 12px;
    border-top: 1px solid var(--color-border);
  }
</style>
