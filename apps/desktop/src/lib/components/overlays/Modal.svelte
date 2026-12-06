<script lang="ts">
  import type { Snippet } from 'svelte';
  import Icon from '$lib/components/icons/Icon.svelte';
  import type { IconName } from '$lib/components/icons';
  import { toneIcon, type Tone } from '../tone';
  import { focusableIn, inertOutside, pushLayer, trapFocus } from './layers';

  let {
    open = $bindable(false),
    dismissible = true,
    title,
    description,
    tone,
    icon,
    children,
    footer,
    onclose
  }: {
    open?: boolean;
    dismissible?: boolean;
    title: string;
    description?: string;
    tone?: Tone;
    icon?: IconName;
    children?: Snippet;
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
    (focusableIn(panel)[0] ?? panel).focus();
    return () => {
      restoreOutside();
      releaseLayer();
      backdrop?.removeEventListener('click', onBackdropClick);
      panel.removeEventListener('keydown', onKeydown);
      previous?.focus();
    };
  });
</script>

{#if open}
  <div class="backdrop" bind:this={backdrop}>
    <dialog
      class="modal"
      aria-modal="true"
      aria-labelledby="{id}-title"
      aria-describedby={description ? `${id}-description` : undefined}
      tabindex="-1"
      bind:this={dialog}
    >
      <header class="modal-header">
        {#if tone}
          <span class="tone-icon {tone}">
            <Icon name={icon ?? toneIcon[tone]} />
          </span>
        {/if}
        <div class="heading">
          <h2 class="text-card-title" id="{id}-title">{title}</h2>
          {#if description}
            <p class="text-secondary" id="{id}-description">{description}</p>
          {/if}
        </div>
      </header>
      {#if children}
        <div class="modal-body">{@render children()}</div>
      {/if}
      {#if footer}
        <footer class="modal-footer">{@render footer()}</footer>
      {/if}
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

  .modal-header {
    display: flex;
    align-items: flex-start;
    gap: 12px;
    padding: 18px 20px 4px;
  }

  .heading {
    display: flex;
    flex-direction: column;
    gap: 4px;
    min-width: 0;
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
</style>
