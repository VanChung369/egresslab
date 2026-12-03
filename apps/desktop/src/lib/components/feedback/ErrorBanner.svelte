<script lang="ts">
  import type { ApiError } from '$lib/api/errors';
  import { hasMessage, t } from '$lib/i18n/index.svelte';
  import Banner from './Banner.svelte';

  let { error, title }: { error: ApiError; title?: string } = $props();

  const key = $derived(`errors.${error.code}`);
  const text = $derived(hasMessage(key) ? t(key) : error.message || t('errors.UNKNOWN_ERROR'));
</script>

<Banner tone="critical" title={title ?? t('errors.title')}>
  <p>{text}</p>
  <p class="text-code-small">
    {error.code}{error.status > 0 ? ` · HTTP ${error.status}` : ''}
  </p>
  {#if error.detail}
    <p class="text-caption">{error.detail}</p>
  {/if}
</Banner>
