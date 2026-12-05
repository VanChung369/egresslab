<script lang="ts">
  import { onDestroy } from 'svelte';
  import Icon from '$lib/components/icons/Icon.svelte';
  import { t } from '$lib/i18n/index.svelte';

  // label: what is copied, for the button's name when several share a view.
  let { value, label }: { value: string; label?: string } = $props();

  const copiedMs = 1500;

  let copied = $state(false);
  const name = $derived(
    copied ? t('common.copied') : label ? t('common.copyWhat', { what: label }) : t('common.copy')
  );
  let timer: number | undefined;

  async function copy(): Promise<void> {
    try {
      await navigator.clipboard.writeText(value);
    } catch {
      return;
    }
    copied = true;
    window.clearTimeout(timer);
    timer = window.setTimeout(() => (copied = false), copiedMs);
  }

  onDestroy(() => window.clearTimeout(timer));
</script>

<button type="button" class="copy" class:copied aria-label={name} title={name} onclick={copy}>
  <Icon name={copied ? 'check' : 'copy'} size={14} />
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
</style>
