<script lang="ts">
  import Banner from '$lib/components/feedback/Banner.svelte';
  import { codeText } from '$lib/features/presentation';
  import { formatDateTime, t } from '$lib/i18n/index.svelte';
  import { routesReadFresh } from '$lib/state/freshness';

  let { view }: { view: { observed_at?: string; error_code?: string } | null } = $props();
</script>

{#if view && !routesReadFresh(view)}
  {#if view.error_code}
    <Banner tone="warning" title={t('profiles.routesUnread')}>{codeText(view.error_code)}</Banner>
  {:else if view.observed_at}
    <Banner tone="warning" title={t('profiles.routesStale')}>
      {t('observe.routesStaleBody', { time: formatDateTime(view.observed_at) })}
    </Banner>
  {:else}
    <Banner tone="warning" title={t('profiles.routesUnread')}>{t('tunnels.notObserved')}</Banner>
  {/if}
{/if}
