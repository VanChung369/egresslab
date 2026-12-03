<script lang="ts">
  import type { Snippet } from 'svelte';
  import { t } from '$lib/i18n/index.svelte';
  import Button from '../buttons/Button.svelte';
  import { pushLayer } from './layers';

  let {
    open = $bindable(false),
    title,
    subtitle,
    header,
    children,
    footer,
    onclose
  }: {
    open?: boolean;
    title: string;
    subtitle?: string;
    header?: Snippet;
    children: Snippet;
    footer?: Snippet;
    onclose?: () => void;
  } = $props();

  const id = $props.id();
  let dialog = $state<HTMLDialogElement>();

  function close(): void {
    open = false;
    onclose?.();
  }

  $effect(() => {
    if (!open || !dialog) return;
    const panel = dialog;
    const previous = document.activeElement as HTMLElement | null;
    const releaseLayer = pushLayer(close);
    panel.show();
    return () => {
      releaseLayer();
      const active = document.activeElement;
      if (!active || active === document.body || panel.contains(active)) previous?.focus();
    };
  });
</script>

{#if open}
  <dialog class="drawer" aria-labelledby="{id}-title" bind:this={dialog}>
    <header class="drawer-header">
      <div class="title-row">
        <div class="heading">
          <h2 class="text-section-title" id="{id}-title">{title}</h2>
          {#if subtitle}
            <span class="text-code-small text-secondary">{subtitle}</span>
          {/if}
        </div>
        <Button variant="ghost" size="sm" icon="close" label={t('common.close')} onclick={close} />
      </div>
      {@render header?.()}
    </header>
    <div class="drawer-body">{@render children()}</div>
    {#if footer}
      <footer class="drawer-footer">{@render footer()}</footer>
    {/if}
  </dialog>
{/if}

<style>
  .drawer {
    position: fixed;
    inset: 0 0 0 auto;
    z-index: var(--layer-drawer);
    display: flex;
    flex-direction: column;
    width: min(var(--layout-drawer-width), 92vw);
    height: auto;
    max-height: none;
    margin: 0;
    padding: 0;
    color: inherit;
    border: 0;
    border-left: 1px solid var(--color-border-strong);
    background: var(--color-surface);
    box-shadow: var(--shadow-floating);
    animation: slide-in 0.2s var(--easing-standard);
  }

  .drawer-header {
    display: flex;
    flex-direction: column;
    gap: 12px;
    padding: 16px 18px 0;
    border-bottom: 1px solid var(--color-border);
  }

  .title-row {
    display: flex;
    align-items: flex-start;
    justify-content: space-between;
    gap: 12px;
    padding-bottom: 12px;
  }

  .heading {
    display: flex;
    flex-direction: column;
    gap: 2px;
    min-width: 0;
  }

  .drawer-body {
    display: flex;
    flex-direction: column;
    gap: 20px;
    flex: 1 1 auto;
    overflow: auto;
    padding: 18px;
  }

  .drawer-footer {
    display: flex;
    flex-wrap: wrap;
    align-items: center;
    gap: 8px;
    padding: 12px 18px;
    border-top: 1px solid var(--color-border);
  }
</style>
