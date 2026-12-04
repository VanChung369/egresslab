<script lang="ts">
  import Banner from '$lib/components/feedback/Banner.svelte';
  import ErrorBanner from '$lib/components/feedback/ErrorBanner.svelte';
  import { codeText } from '$lib/features/presentation';
  import { formatDateTime, t } from '$lib/i18n/index.svelte';
  import { profilesState, routesCondition, routesConditions } from '$lib/state/profiles.svelte';

  const profiles = profilesState();
  const condition = $derived(routesCondition());
</script>

{#if condition === routesConditions.failed && profiles.routesError}
  <ErrorBanner error={profiles.routesError} title={t('profiles.routesFailed')} />
{:else if condition === routesConditions.unread && profiles.routes?.error_code}
  <Banner tone="warning" title={t('profiles.routesUnread')}>
    {codeText(profiles.routes.error_code)}
  </Banner>
{:else if condition === routesConditions.stale && profiles.routes?.observed_at}
  <Banner tone="warning" title={t('profiles.routesStale')}>
    {t('profiles.routesStaleBody', { time: formatDateTime(profiles.routes.observed_at) })}
  </Banner>
{/if}
