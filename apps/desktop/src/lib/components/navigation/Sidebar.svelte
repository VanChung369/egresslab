<script lang="ts">
  import type { Snippet } from 'svelte';
  import Logo from '$lib/components/brand/Logo.svelte';
  import { t } from '$lib/i18n/index.svelte';

  let { children, footer }: { children: Snippet; footer?: Snippet } = $props();
</script>

<aside class="sidebar">
  <header class="brand">
    <Logo size={28} />
    <div class="brand-text">
      <p class="name">EgressLab</p>
      <p class="text-caption">{t('app.tagline')}</p>
    </div>
  </header>
  <nav class="nav" aria-label={t('nav.main')}>
    {@render children()}
  </nav>
  {#if footer}
    <footer class="footer">{@render footer()}</footer>
  {/if}
</aside>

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
