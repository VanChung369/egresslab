<script lang="ts">
  import type { Snippet } from 'svelte';
  import Button from '$lib/components/buttons/Button.svelte';
  import Icon from '$lib/components/icons/Icon.svelte';
  import type { IconName } from '$lib/components/icons';
  import { t } from '$lib/i18n/index.svelte';
  import { toneIcon, type Tone } from '../tone';
  import { focusableIn, inertOutside, pushLayer, trapFocus } from './layers';

  let {
    open = $bindable(false),
    dismissible = true,
    width = 'default',
    title,
    description,
    stepLabel,
    stepTitle,
    stepDescription,
    tone,
    icon,
    side,
    headerExtra,
    children,
    footerStart,
    footer,
    onclose
  }: {
    open?: boolean;
    dismissible?: boolean;
    width?: 'default' | 'md' | 'lg';
    title: string;
    description?: string;
    stepLabel?: string;
    stepTitle?: string;
    stepDescription?: string;
    tone?: Tone;
    icon?: IconName;
    side?: Snippet;
    headerExtra?: Snippet;
    children?: Snippet;
    footerStart?: Snippet;
    footer?: Snippet;
    onclose?: () => void;
  } = $props();

  const id = $props.id();
  let backdrop = $state<HTMLDivElement>();
  let dialog = $state<HTMLDialogElement>();

  function close(): void {
    if (!dismissible) return;
    open = false;
    onclose?.();
  }

  $effect(() => {
    if (!open || !backdrop || !dialog) return;
    const previous = document.activeElement as HTMLElement | null;
    const panel = dialog;
    const releaseLayer = pushLayer(close);
    const onBackdropClick = (event: MouseEvent) => {
      if (event.target === backdrop) close();
    };
    const onKeydown = (event: KeyboardEvent) => trapFocus(event, panel);
    backdrop.addEventListener('click', onBackdropClick);
    panel.addEventListener('keydown', onKeydown);
    const restoreOutside = inertOutside(backdrop);
    panel.show();
    const main = panel.querySelector<HTMLElement>('.modal-main') ?? panel;
    (focusableIn(main)[0] ?? main).focus();
    return () => {
      panel.close();
      restoreOutside();
      releaseLayer();
      backdrop?.removeEventListener('click', onBackdropClick);
      panel.removeEventListener('keydown', onKeydown);
      queueMicrotask(() => {
        if (!previous?.isConnected || previous.closest('[inert]')) return;
        const activeModal = [...document.querySelectorAll('dialog[open][aria-modal="true"]')]
          .filter((candidate) => !candidate.closest('[inert]'))
          .at(-1);
        if (!activeModal || activeModal.contains(previous)) previous.focus();
      });
    };
  });
</script>

{#if open}
  <div class="backdrop" bind:this={backdrop}>
    <dialog
      class="modal"
      class:wide={side !== undefined}
      class:md={side === undefined && width === 'md'}
      class:lg={side === undefined && width === 'lg'}
      aria-modal="true"
      aria-labelledby="{id}-title"
      aria-describedby={description ? `${id}-description` : undefined}
      tabindex="-1"
      bind:this={dialog}
    >
      {#if side}<aside class="modal-side">{@render side()}</aside>{/if}
      <div class="modal-main" tabindex="-1">
        {#if side !== undefined}
          <header class="wizard-header">
            <div class="heading">
              {#if stepLabel}
                <span class="text-caption">{stepLabel}</span>
              {/if}
              <h2 class="text-section-title" id="{id}-title">{stepTitle ?? title}</h2>
              {#if stepDescription}
                <p class="text-secondary" id="{id}-description">{stepDescription}</p>
              {/if}
            </div>
            {#if dismissible}
              <Button variant="ghost" icon="close" label={t('common.close')} onclick={close} />
            {/if}
          </header>
        {:else}
          <header class="modal-header">
            {#if tone}
              <span class="tone-icon {tone}">
                <Icon name={icon ?? toneIcon[tone]} />
              </span>
            {/if}
            <div class="heading">
              <h2
                class={width === 'default' && tone ? 'text-card-title' : 'text-section-title'}
                id="{id}-title"
              >
                {title}
              </h2>
              {#if description}
                <p class="text-secondary" id="{id}-description">{description}</p>
              {/if}
              {#if headerExtra}
                <div class="header-extra">{@render headerExtra()}</div>
              {/if}
            </div>
            {#if dismissible && !tone}
              <Button variant="ghost" icon="close" label={t('common.close')} onclick={close} />
            {/if}
          </header>
        {/if}
        {#if children}
          <div class="modal-body">{@render children()}</div>
        {/if}
        {#if footer || footerStart}
          <footer class="modal-footer">
            {#if footerStart}
              <div class="footer-start">{@render footerStart()}</div>
            {/if}
            <div class="footer-end">{@render footer?.()}</div>
          </footer>
        {/if}
      </div>
    </dialog>
  </div>
{/if}

<style>
  .backdrop {
    position: fixed;
    inset: 0;
    z-index: var(--layer-modal);
    display: flex;
    align-items: center;
    justify-content: center;
    padding: 24px;
    background: var(--color-backdrop);
    animation: fade-in 0.15s ease-out;
  }

  .modal {
    position: static;
    display: flex;
    flex-direction: column;
    width: min(560px, 100%);
    max-height: calc(100vh - 48px);
    margin: 0;
    padding: 0;
    overflow: auto;
    color: inherit;
    border-radius: var(--radius-card);
    border: 1px solid var(--color-border-strong);
    background: var(--color-surface);
    box-shadow: var(--shadow-floating);
    animation: pop-in var(--duration-enter) var(--easing-standard);
  }

  .md {
    width: min(640px, 100%);
  }

  .lg {
    width: min(760px, 100%);
  }

  .modal-header {
    display: flex;
    align-items: flex-start;
    gap: 12px;
    padding: 18px 20px 4px;
  }

  .wizard-header {
    display: flex;
    align-items: flex-start;
    gap: 12px;
    padding: 18px 28px 14px;
    border-bottom: 1px solid var(--color-border);
  }

  .modal-main {
    display: flex;
    flex-direction: column;
    flex: 1 1 auto;
    min-width: 0;
    min-height: 0;
  }

  .wide {
    display: grid;
    grid-template-columns: 248px minmax(0, 1fr);
    width: min(980px, 100%);
    height: min(680px, calc(100vh - 48px));
    overflow: hidden;
  }

  .modal-side {
    display: flex;
    flex-direction: column;
    min-height: 0;
    overflow: auto;
    padding: 20px 14px;
    border-right: 1px solid var(--color-border);
    background: var(--color-surface-raised);
  }

  .wide .modal-body {
    flex: 1 1 auto;
    min-height: 0;
    overflow: auto;
    padding: 22px 28px;
    gap: 18px;
  }
  .wide .modal-footer {
    flex-wrap: wrap;
    padding: 12px 28px;
    border-radius: 0;
  }

  @media (max-width: 820px) {
    .wide {
      grid-template-columns: minmax(0, 1fr);
      height: auto;
      max-height: calc(100vh - 48px);
    }
    .modal-side {
      padding: 8px;
      border-right: 0;
      border-bottom: 1px solid var(--color-border);
    }
    .wizard-header {
      padding: 14px 18px;
    }
    .wide .modal-body {
      padding: 14px 18px;
    }
    .wide .modal-footer {
      padding: 12px 18px;
    }
  }

  .heading {
    display: flex;
    flex: 1 1 auto;
    flex-direction: column;
    gap: 4px;
    min-width: 0;
  }

  .header-extra {
    margin-top: 6px;
  }

  .tone-icon {
    flex: none;
    display: grid;
    place-items: center;
    width: 26px;
    height: 26px;
    border-radius: 50%;
    border: 1.5px solid var(--color-border-strong);
    color: var(--color-text-muted);
  }

  .success {
    border-color: var(--color-success);
    color: var(--color-success);
  }

  .warning {
    border-color: var(--color-warning);
    color: var(--color-warning);
  }

  .critical {
    border-color: var(--color-critical);
    color: var(--color-critical);
  }

  .info {
    border-color: var(--color-info);
    color: var(--color-info);
  }

  .accent {
    border-color: var(--color-accent);
    color: var(--color-accent);
  }

  .modal-body {
    display: flex;
    flex-direction: column;
    gap: 14px;
    padding: 12px 20px 20px;
    overflow: auto;
  }

  .modal-footer {
    display: flex;
    justify-content: flex-end;
    align-items: center;
    gap: 8px;
    padding: 12px 20px;
    border-top: 1px solid var(--color-border);
    border-radius: 0 0 var(--radius-card) var(--radius-card);
    background: var(--color-surface-raised);
  }

  .footer-start {
    margin-right: auto;
    display: flex;
    align-items: center;
    gap: 8px;
  }

  .footer-end {
    display: flex;
    align-items: center;
    gap: 8px;
    flex-wrap: wrap;
  }
</style>
