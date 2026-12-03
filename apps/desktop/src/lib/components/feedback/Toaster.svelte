<script lang="ts">
  import Icon from '$lib/components/icons/Icon.svelte';
  import { t } from '$lib/i18n/index.svelte';
  import { staysActive } from '../overlays/layers';
  import { toneIcon } from '../tone';
  import { dismissToast, toasts } from './toasts.svelte';
</script>

<section class="toaster" aria-label={t('common.notifications')} aria-live="polite" {...staysActive}>
  <ol class="toasts">
    {#each toasts as toast (toast.id)}
      <li class="toast">
        <span class="icon {toast.tone}">
          <Icon name={toneIcon[toast.tone]} />
        </span>
        <div class="content">
          <p class="title">{toast.title}</p>
          {#if toast.body}
            <p class="text-secondary">{toast.body}</p>
          {/if}
        </div>
        <button
          type="button"
          class="dismiss"
          aria-label={t('common.dismiss')}
          onclick={() => dismissToast(toast.id)}
        >
          <Icon name="close" size={14} />
        </button>
      </li>
    {/each}
  </ol>
</section>

<style>
  .toaster {
    position: fixed;
    right: 20px;
    bottom: 20px;
    z-index: var(--layer-toast);
    width: min(380px, calc(100vw - 40px));
    pointer-events: none;
  }

  .toasts {
    display: flex;
    flex-direction: column;
    gap: 8px;
    margin: 0;
    padding: 0;
    list-style: none;
  }

  .toast {
    display: flex;
    align-items: flex-start;
    gap: 10px;
    padding: 12px 12px 12px 14px;
    border-radius: var(--radius-node);
    border: 1px solid var(--color-border-strong);
    background: var(--color-surface-raised);
    box-shadow: var(--shadow-floating);
    animation: rise-in 0.22s var(--easing-standard);
    pointer-events: auto;
  }

  .icon {
    margin-top: 2px;
  }

  .success {
    color: var(--color-success);
  }

  .warning {
    color: var(--color-warning);
  }

  .critical {
    color: var(--color-critical);
  }

  .info {
    color: var(--color-info);
  }

  .accent {
    color: var(--color-accent);
  }

  .neutral {
    color: var(--color-text-muted);
  }

  .content {
    display: flex;
    flex-direction: column;
    gap: 2px;
    flex: 1 1 auto;
    min-width: 0;
  }

  .title {
    font-weight: 600;
  }

  .dismiss {
    display: inline-grid;
    place-items: center;
    padding: 2px;
    border: 0;
    border-radius: 4px;
    background: transparent;
    color: var(--color-text-muted);
    cursor: pointer;
  }

  .dismiss:hover {
    color: var(--color-text);
    background: var(--color-hover);
  }
</style>
