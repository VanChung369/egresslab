<script lang="ts">
  import type { ApiError } from '$lib/api/errors';
  import { hasMessage, t } from '$lib/i18n/index.svelte';

  let { error, title }: { error: ApiError; title?: string } = $props();

  const key = $derived(`errors.${error.code}`);
  const text = $derived(hasMessage(key) ? t(key) : error.message || t('errors.UNKNOWN_ERROR'));
</script>

<div class="banner" role="alert">
  <strong>{title ?? t('errors.title')}</strong>
  <span>{text}</span>
  <code>{error.code}{error.status > 0 ? ` · HTTP ${error.status}` : ''}</code>
  {#if error.detail}
    <span class="detail">{error.detail}</span>
  {/if}
</div>

<style>
  .banner {
    display: flex;
    flex-wrap: wrap;
    gap: 8px;
    align-items: baseline;
    padding: 10px 14px;
    border: 1px solid var(--color-critical-border);
    background: var(--color-critical-background);
    border-radius: 8px;
    margin-bottom: 16px;
  }

  code {
    color: var(--color-critical);
  }

  .detail {
    flex-basis: 100%;
    color: var(--color-text-muted);
    font-size: 12px;
  }
</style>
