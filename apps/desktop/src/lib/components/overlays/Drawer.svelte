<script lang="ts">
  import type { Snippet } from 'svelte';
  import Icon from '$lib/components/icons/Icon.svelte';
  import type { IconName } from '$lib/components/icons';
  import CopyButton from '$lib/components/status/CopyButton.svelte';
  import { t } from '$lib/i18n/index.svelte';
  import Button from '../buttons/Button.svelte';
  import { pushLayer } from './layers';

  let {
    open = $bindable(false),
    title,
    subtitle,
    icon,
    iconTone = 'accent',
    badge,
    copyValue,
    copyLabel,
    header,
    children,
    footer,
    onclose
  }: {
    open?: boolean;
    title: string;
    subtitle?: string;
    icon?: IconName;
    iconTone?: 'accent' | 'success' | 'info';
    badge?: Snippet;
    copyValue?: string;
    copyLabel?: string;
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
  <div
    class="drawer-backdrop"
    role="presentation"
    onclick={(event) => {
      if (event.target === event.currentTarget) close();
    }}
  >
    <dialog class="drawer" aria-labelledby="{id}-title" bind:this={dialog}>
      <header class="drawer-header">
        <div class="title-row" class:has-tabs={header !== undefined}>
          {#if icon}
            <span class="drawer-icon {iconTone}">
              <Icon name={icon} size={18} />
            </span>
          {/if}
          <div class="heading">
            <div class="title-line">
              <h2 class="text-section-title text-truncate" id="{id}-title">{title}</h2>
              {#if badge}
                {@render badge()}
              {/if}
            </div>
            {#if subtitle}
              <div class="sub-line">
                <span class="text-code-small text-secondary text-truncate">{subtitle}</span>
                {#if copyValue}
                  <CopyButton value={copyValue} label={copyLabel ?? subtitle} />
                {/if}
              </div>
            {/if}
          </div>
          <Button
            variant="ghost"
            size="sm"
            icon="close"
            label={t('common.close')}
            onclick={close}
          />
        </div>
        {@render header?.()}
      </header>
      <div class="drawer-body">{@render children()}</div>
      {#if footer}
        <footer class="drawer-footer">{@render footer()}</footer>
      {/if}
    </dialog>
  </div>
{/if}

<style>
  .drawer-backdrop {
    position: fixed;
    top: var(--layout-topbar-height);
    right: 0;
    bottom: 0;
    left: 0;
    z-index: var(--layer-drawer);
    background: rgba(0, 0, 0, 0.25);
  }

  .drawer {
    position: absolute;
    top: 0;
    right: 0;
    bottom: 0;
    left: auto;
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

  .drawer-header :global([role='tablist']) {
    box-shadow: none;
    margin-inline: -10px;
    width: calc(100% + 20px);
  }

  .title-row {
    display: flex;
    align-items: center;
    gap: 12px;
    padding-bottom: 12px;
  }

  .title-row.has-tabs {
    padding-bottom: 0;
  }

  .drawer-icon {
    flex: none;
    display: grid;
    place-items: center;
    width: 36px;
    height: 36px;
    border-radius: 9px;
  }

  .drawer-icon.accent {
    background: var(--color-accent-background);
    color: var(--color-accent);
  }

  .drawer-icon.success {
    background: var(--color-success-background);
    color: var(--color-success);
  }

  .drawer-icon.info {
    background: var(--color-info-background);
    color: var(--color-info);
  }

  .heading {
    display: flex;
    flex: 1 1 auto;
    flex-direction: column;
    gap: 4px;
    min-width: 0;
  }

  .title-line {
    display: flex;
    align-items: center;
    gap: 8px;
    flex-wrap: wrap;
    min-width: 0;
  }

  .sub-line {
    display: flex;
    align-items: center;
    gap: 8px;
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
    background: var(--color-surface-raised);
  }
</style>
