<script lang="ts">
  import Banner from '$lib/components/feedback/Banner.svelte';
  import Loading from '$lib/components/feedback/Loading.svelte';
  import { codeText } from '$lib/features/presentation';
  import { formatDateTime, t } from '$lib/i18n/index.svelte';
  import { routesPending, routesReadFresh } from '$lib/state/freshness';

  let { view }: { view: { observed_at?: string; error_code?: string } | null } = $props();
</script>

{#if routesPending(view)}
  <Loading inline label={t('observe.routesReading')} />
{:else if view && !routesReadFresh(view)}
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
