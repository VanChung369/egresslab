<script lang="ts">
  import { onDestroy } from 'svelte';
  import Icon from '$lib/components/icons/Icon.svelte';
  import { showToast } from '$lib/components/feedback/toasts.svelte';
  import { t } from '$lib/i18n/index.svelte';
  import { copyText } from '$lib/state/clipboard';

  // label: what is copied, for the button's name when several share a view. secret: a credential,
  // cleared from the clipboard after a while.
  let {
    value,
    label,
    secret = false
  }: { value: string; label?: string; secret?: boolean } = $props();

  const copiedMs = 1500;

  let outcome = $state<'copied' | 'failed' | null>(null);
  const name = $derived(
    outcome === 'copied'
      ? t('common.copied')
      : outcome === 'failed'
        ? t('common.copyFailed')
        : label
          ? t('common.copyWhat', { what: label })
          : t('common.copy')
  );
  let timer: number | undefined;

  async function copy(): Promise<void> {
    try {
      await copyText(value, secret);
      outcome = 'copied';
    } catch {
      outcome = 'failed';
      showToast({ tone: 'critical', title: t('common.copyFailed') });
    }
    window.clearTimeout(timer);
    timer = window.setTimeout(() => (outcome = null), copiedMs);
  }

  onDestroy(() => window.clearTimeout(timer));
</script>

<button
  type="button"
  class="copy"
  class:copied={outcome === 'copied'}
  class:failed={outcome === 'failed'}
  aria-label={name}
  title={name}
  onclick={copy}
>
  <Icon
    name={outcome === 'copied' ? 'check' : outcome === 'failed' ? 'x-circle' : 'copy'}
    size={14}
  />
</button>

<style>
  .copy {
    display: inline-grid;
    place-items: center;
    padding: 2px;
    border: 0;
    border-radius: 4px;
    background: transparent;
    color: var(--color-text-muted);
    cursor: pointer;
  }

  .copy:hover {
    color: var(--color-text);
    background: var(--color-hover);
  }

  .copied {
    color: var(--color-success);
  }

  .failed {
    color: var(--color-critical);
  }
</style>
