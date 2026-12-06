<script lang="ts">
  import { onMount } from 'svelte';
  import { replaceState } from '$app/navigation';
  import { page } from '$app/state';
  import Button from '$lib/components/buttons/Button.svelte';
  import Card from '$lib/components/data/Card.svelte';
  import KeyValueList from '$lib/components/data/KeyValueList.svelte';
  import Banner from '$lib/components/feedback/Banner.svelte';
  import EmptyState from '$lib/components/feedback/EmptyState.svelte';
  import ErrorBanner from '$lib/components/feedback/ErrorBanner.svelte';
  import Loading from '$lib/components/feedback/Loading.svelte';
  import CheckRow from '$lib/components/patterns/CheckRow.svelte';
  import Badge from '$lib/components/status/Badge.svelte';
  import CopyButton from '$lib/components/status/CopyButton.svelte';
  import StatusDot from '$lib/components/status/StatusDot.svelte';
  import type { Tone } from '$lib/components/tone';
  import { apiConfig } from '$lib/api/config';
  import PageHeader from '$lib/features/PageHeader.svelte';
  import RoutesFreshness from '$lib/features/RoutesFreshness.svelte';
  import { codeText, routeTone, shortId } from '$lib/features/presentation';
  import { formatDateTime, t, type MessageKey } from '$lib/i18n/index.svelte';
  import { routesReadFresh } from '$lib/state/freshness';
  import { ipStatus } from '$lib/state/observability.svelte';
  import { startPolling } from '$lib/state/polling';
  import { profileName } from '$lib/state/profiles.svelte';
  import { endpointName } from '$lib/state/proxy-endpoints.svelte';
  import { runtimeLabel } from '$lib/state/runtime.svelte';
  import { ipEventKind, type IPEventKind, type IPStatus } from '$lib/types/ip-status';
  import { routeState } from '$lib/types/routes';

  const read = ipStatus.state;

  let selectedId = $state<string | null>(null);

  onMount(() => startPolling(ipStatus.refresh, apiConfig.snapshotPollMs));

  const items = $derived(read.view?.items ?? []);
  let handledUrl: URL | undefined;
  $effect(() => {
    const url = page.url;
    const reservation = url.searchParams.get('reservation');
    if (
      url !== handledUrl &&
      reservation &&
      items.some((item) => item.reservation_id === reservation)
    ) {
      handledUrl = url;
      selectedId = reservation;
      replaceState('/ip-intelligence', page.state);
    }
  });
  const fresh = $derived(routesReadFresh(read.view));
  const selected = $derived(
    items.find((item) => item.reservation_id === selectedId) ?? items[0] ?? null
  );

  const kindTone: Record<IPEventKind, Tone> = {
    [ipEventKind.reserved]: 'accent',
    [ipEventKind.released]: 'neutral',
    [ipEventKind.checkMatched]: 'success',
    [ipEventKind.checkMismatch]: 'critical',
    [ipEventKind.checkFailed]: 'critical'
  };

  const checkLabel: Partial<Record<IPEventKind, MessageKey>> = {
    [ipEventKind.checkMatched]: 'ip.check.check_matched',
    [ipEventKind.checkMismatch]: 'ip.check.check_mismatch',
    [ipEventKind.checkFailed]: 'ip.check.check_failed'
  };

  // A route state is the routes' to tell: an old or unread view tells none.
  function statusOf(item: IPStatus): { tone: Tone; label: string } {
    const state = fresh ? item.route_state : routeState.unknown;
    return { tone: routeTone[state], label: t(`routes.state.${state}`) };
  }

  function monitorOf(item: IPStatus): { tone: Tone; label: string; body: string } {
    if (!fresh || !read.view?.observed_at)
      return {
        tone: 'neutral',
        label: t('ip.verification.unknown'),
        body: t('ip.verification.monitorStale')
      };
    const body = t('ip.verification.monitorBody', { time: formatDateTime(read.view.observed_at) });
    if (!item.lease_prepared)
      return { tone: 'warning', label: t('ip.verification.notPrepared'), body };
    return item.monitor_healthy
      ? { tone: 'success', label: t('profiles.monitor.healthy'), body }
      : { tone: 'warning', label: t('profiles.monitor.unhealthy'), body };
  }

  const history = $derived(
    selected
      ? (read.view?.history ?? []).filter(
          (entry) =>
            entry.reservation_id === selected.reservation_id ||
            entry.egress_ipv4 === selected.egress_ipv4
        )
      : []
  );

  const routeItems = $derived(
    selected
      ? [
          { label: t('ip.route.profile'), value: profileName(selected.profile_id) },
          { label: t('ip.route.runtime'), value: runtimeLabel(selected.runtime_id) },
          { label: t('ip.route.namespace'), value: selected.namespace, mono: true },
          { label: t('ip.route.generation'), value: selected.generation, mono: true },
          { label: t('ip.route.reservedAt'), value: formatDateTime(selected.reserved_at) },
          { label: t('ip.route.reservationId'), value: selected.reservation_id, mono: true },
          {
            label: t('ip.route.endpoints'),
            value: selected.endpoint_ids.map(endpointName).join(', ') || t('ip.route.noEndpoints')
          }
        ]
      : []
  );
</script>

<PageHeader title={t('ip.title')} description={t('ip.description')}>
  {#snippet actions()}
    <Button icon="refresh" onclick={() => void ipStatus.refresh()}>{t('common.refresh')}</Button>
  {/snippet}
</PageHeader>

<Banner tone="info" icon="shield-check" title={t('ip.noLookup.title')}>
  {t('ip.noLookup.body')}
</Banner>

{#if read.error}
  <ErrorBanner error={read.error} title={t('ip.loadFailed')} />
{:else}
  <RoutesFreshness view={read.view} />
{/if}

{#if !read.loaded}
  <Card>
    <Loading label={t('ip.loading')} />
  </Card>
{:else if !read.view}
  <!-- Not read: the error banner says so, and nothing is claimed empty. -->
{:else if !selected}
  <Card>
    <EmptyState icon="globe" title={t('ip.empty')} description={t('ip.emptyBody')} />
  </Card>
{:else}
  {@const status = statusOf(selected)}
  {@const monitor = monitorOf(selected)}
  {@const check = selected.last_check}
  <div class="layout">
    <Card title={t('ip.list')} count={items.length} flush>
      <ul class="list">
        {#each items as item (item.reservation_id)}
          {@const itemStatus = statusOf(item)}
          <li>
            <button
              type="button"
              class="ip-item"
              class:on={item === selected}
              aria-current={item === selected ? 'true' : undefined}
              onclick={() => (selectedId = item.reservation_id)}
            >
              <span class="ip text-code">{item.egress_ipv4}</span>
              <span class="text-caption">{profileName(item.profile_id)}</span>
              <span class="badge">
                <Badge tone={itemStatus.tone}>{itemStatus.label}</Badge>
              </span>
            </button>
          </li>
        {/each}
      </ul>
    </Card>

    <div class="detail">
      <Card>
        <div class="address">
          <span class="text-page-title address-text">{selected.egress_ipv4}</span>
          <CopyButton value={selected.egress_ipv4} />
          <Badge tone={status.tone}>{status.label}</Badge>
        </div>
        {#snippet footer()}
          <a href={`/profiles?profile=${encodeURIComponent(selected.profile_id)}`}
            >{t('profiles.details')}</a
          >
          <a href={`/topology?profile=${encodeURIComponent(selected.profile_id)}`}
            >{t('topology.title')}</a
          >
        {/snippet}
      </Card>

      <Card title={t('ip.verification.title')}>
        <div class="sources">
          <CheckRow
            status="pass"
            title={t('ip.verification.probe')}
            description={t('ip.verification.probeBody', {
              time: formatDateTime(selected.probed_at)
            })}
            label={t('ip.verification.passed')}
          />
          <CheckRow
            status={monitor.tone === 'success'
              ? 'pass'
              : monitor.tone === 'warning'
                ? 'warn'
                : 'pending'}
            title={t('ip.verification.monitor')}
            description={monitor.body}
            label={monitor.label}
          />
          {#if check}
            <CheckRow
              status={check.kind === ipEventKind.checkMatched ? 'pass' : 'fail'}
              title={t('ip.verification.check')}
              description={check.kind === ipEventKind.checkMismatch
                ? t('ip.verification.mismatchBody')
                : check.error_code
                  ? codeText(check.error_code)
                  : t('ip.verification.checkBody', {
                      endpoint: check.endpoint_id
                        ? endpointName(check.endpoint_id)
                        : t('common.empty'),
                      time: formatDateTime(check.at)
                    })}
              label={t(checkLabel[check.kind] ?? 'ip.check.check_failed')}
            />
          {:else}
            <CheckRow
              status="pending"
              title={t('ip.verification.check')}
              description={t('ip.verification.checkNone')}
              label={t('ip.route.noEndpoints')}
            />
          {/if}
        </div>
      </Card>

      <div class="columns">
        <Card title={t('ip.route.title')}>
          <KeyValueList items={routeItems} />
        </Card>

        <Card title={t('ip.history.title')}>
          {#snippet actions()}
            <span class="text-caption">{t('ip.history.note')}</span>
          {/snippet}
          {#if history.length === 0}
            <p class="text-secondary">{t('ip.history.empty')}</p>
          {:else}
            <ol class="timeline">
              {#each history as entry, index (index)}
                <li>
                  <time class="text-caption" datetime={entry.at}>{formatDateTime(entry.at)}</time>
                  <span class="dot"><StatusDot tone={kindTone[entry.kind]} /></span>
                  <div class="entry">
                    <span>{t(`ip.history.kind.${entry.kind}`)}</span>
                    {#if entry.reservation_id && entry.reservation_id !== selected.reservation_id}
                      <span class="text-caption">
                        {t('ip.history.otherHold', { id: shortId(entry.reservation_id) })}
                      </span>
                    {/if}
                    {#if entry.endpoint_id}
                      <span class="text-caption">{endpointName(entry.endpoint_id)}</span>
                    {/if}
                    {#if entry.error_code}
                      <span class="text-caption">{codeText(entry.error_code)}</span>
                    {/if}
                  </div>
                </li>
              {/each}
            </ol>
          {/if}
        </Card>
      </div>
    </div>
  </div>
{/if}

<style>
  .layout {
    display: grid;
    grid-template-columns: 280px minmax(0, 1fr);
    gap: var(--space-lg);
    align-items: start;
  }

  .list {
    display: flex;
    flex-direction: column;
    gap: 6px;
    margin: 0;
    padding: var(--space-sm);
    list-style: none;
  }

  .ip-item {
    display: grid;
    grid-template-columns: minmax(0, 1fr) auto;
    grid-template-areas: 'ip badge' 'profile badge';
    gap: 2px var(--space-sm);
    align-items: center;
    width: 100%;
    padding: 10px 12px;
    border: 1px solid var(--color-border-strong);
    border-radius: var(--radius-node);
    background: var(--color-surface);
    color: var(--color-text);
    text-align: left;
    cursor: pointer;
    transition:
      border-color var(--duration-fast),
      background var(--duration-fast);
  }

  .ip-item:hover {
    border-color: var(--color-text-muted);
  }

  .ip-item.on {
    border-color: var(--color-accent);
    background: var(--color-accent-background);
  }

  .ip {
    grid-area: ip;
    font-weight: 500;
  }

  .ip-item .text-caption {
    grid-area: profile;
  }

  .badge {
    grid-area: badge;
  }

  .detail {
    display: flex;
    flex-direction: column;
    gap: var(--space-lg);
    min-width: 0;
  }

  .address {
    display: flex;
    flex-wrap: wrap;
    align-items: center;
    gap: var(--space-sm);
  }

  .address-text {
    font-family: var(--font-mono);
    font-variant-ligatures: none;
  }

  .sources {
    display: flex;
    flex-direction: column;
  }

  .columns {
    display: grid;
    grid-template-columns: repeat(auto-fit, minmax(min(360px, 100%), 1fr));
    gap: var(--space-lg);
    align-items: start;
  }

  .timeline {
    display: flex;
    flex-direction: column;
    margin: 0;
    padding: 0;
    list-style: none;
  }

  .timeline li {
    position: relative;
    display: grid;
    grid-template-columns: 150px 16px minmax(0, 1fr);
    gap: 10px;
    align-items: baseline;
    padding: 6px 0;
  }

  .timeline li:not(:last-child)::before {
    content: '';
    position: absolute;
    left: 167px;
    top: 20px;
    bottom: -6px;
    width: 1px;
    background: var(--color-border);
  }

  .dot {
    display: grid;
    place-items: center;
  }

  .entry {
    display: flex;
    flex-direction: column;
    gap: 1px;
    min-width: 0;
    font-size: 13px;
  }

  @media (max-width: 1100px) {
    .layout {
      grid-template-columns: minmax(0, 1fr);
    }
  }
</style>
