<script lang="ts">
  import Button from '$lib/components/buttons/Button.svelte';
  import Card from '$lib/components/data/Card.svelte';
  import KeyValueList from '$lib/components/data/KeyValueList.svelte';
  import Table from '$lib/components/data/Table.svelte';
  import EmptyState from '$lib/components/feedback/EmptyState.svelte';
  import ErrorBanner from '$lib/components/feedback/ErrorBanner.svelte';
  import Skeleton from '$lib/components/feedback/Skeleton.svelte';
  import Lifecycle from '$lib/components/patterns/Lifecycle.svelte';
  import type { LifecycleState } from '$lib/components/patterns/lifecycle';
  import Badge from '$lib/components/status/Badge.svelte';
  import PageHeader from '$lib/features/PageHeader.svelte';
  import { codeText, routeTone, shortId } from '$lib/features/presentation';
  import { formatDateTime, t } from '$lib/i18n/index.svelte';
  import { activeOperation } from '$lib/state/operations.svelte';
  import {
    profileName,
    profileRoute,
    profilesState,
    refreshProfiles,
    type ProfileRoute
  } from '$lib/state/profiles.svelte';
  import { runtimeLabel } from '$lib/state/runtime.svelte';
  import type { ManagedTunnel } from '$lib/types/tunnels';

  const profiles = profilesState();

  const tunnels = $derived(
    (profiles.tunnels?.items ?? []).filter((tunnel) => tunnel.state !== 'disconnected')
  );
  const reservations = $derived(profiles.reservations?.items ?? []);

  function lifecycle(tunnel: ManagedTunnel, route: ProfileRoute) {
    const reached = [
      tunnel.lab_state !== undefined,
      tunnel.lab_state === 'tunnel_configured',
      route.reservation !== undefined,
      route.lease?.prepared === true,
      route.lease?.monitor_healthy === true
    ];
    const labels = [
      t('tunnels.step.lab'),
      t('tunnels.step.tunnel'),
      t('tunnels.step.reserved'),
      t('tunnels.step.lease'),
      t('tunnels.step.monitor')
    ];
    const busy = activeOperation()?.profile_id === tunnel.profile_id;
    const next = reached.indexOf(false);

    return labels.map((label, index) => {
      let state: LifecycleState = 'pending';
      if (reached[index]) state = 'done';
      else if (index === next)
        state = busy ? 'current' : tunnel.state === 'attention' ? 'failed' : 'pending';
      return { label, state };
    });
  }
</script>

<PageHeader title={t('tunnels.title')} description={t('tunnels.description')}>
  {#snippet actions()}
    <Button icon="refresh" onclick={() => void refreshProfiles()}>{t('common.refresh')}</Button>
  {/snippet}
</PageHeader>

{#if profiles.routesError}
  <ErrorBanner error={profiles.routesError} title={t('profiles.routesFailed')} />
{/if}

{#if !profiles.loaded}
  <Card>
    <div class="loading" role="status" aria-label={t('tunnels.loading')}>
      <Skeleton width="40%" />
      <Skeleton />
    </div>
  </Card>
{:else}
  <p class="text-secondary observed">
    {#if profiles.tunnels?.observed_at}
      {t('tunnels.observedAt', { time: formatDateTime(profiles.tunnels.observed_at) })}
    {:else}
      {t('tunnels.notObserved')}
    {/if}
    {#if profiles.tunnels?.error_code}
      · {codeText(profiles.tunnels.error_code)}
    {/if}
  </p>

  {#if tunnels.length === 0}
    <Card>
      <EmptyState icon="network" title={t('tunnels.empty')} />
    </Card>
  {:else}
    <div class="grid">
      {#each tunnels as tunnel (tunnel.profile_id)}
        {@const route = profileRoute(tunnel.profile_id)}
        <Card title={profileName(tunnel.profile_id)}>
          {#snippet actions()}
            <Badge tone={routeTone[tunnel.state]}>{t(`routes.state.${tunnel.state}`)}</Badge>
          {/snippet}
          <div class="tunnel">
            <Lifecycle label={t('tunnels.lifecycle')} steps={lifecycle(tunnel, route)} />
            <KeyValueList
              items={[
                { label: t('tunnels.runtime'), value: runtimeLabel(tunnel.runtime_id) },
                {
                  label: t('tunnels.namespace'),
                  value: tunnel.namespace ?? t('common.empty'),
                  mono: true
                },
                {
                  label: t('tunnels.generation'),
                  value: tunnel.generation ? shortId(tunnel.generation, 22) : t('common.empty'),
                  mono: true
                },
                {
                  label: t('tunnels.labState'),
                  value: tunnel.lab_state ?? t('common.empty'),
                  mono: true
                },
                {
                  label: t('tunnels.reservedIp'),
                  value: route.reservation?.egress_ipv4 ?? t('common.empty'),
                  mono: true
                },
                {
                  label: t('tunnels.monitor'),
                  value: !route.lease?.prepared
                    ? t('common.empty')
                    : route.lease.monitor_healthy
                      ? t('profiles.monitor.healthy')
                      : t('profiles.monitor.unhealthy')
                }
              ]}
            />
            {#if tunnel.error_code}
              <p class="note text-secondary">{codeText(tunnel.error_code)}</p>
            {/if}
          </div>
        </Card>
      {/each}
    </div>
  {/if}

  <Card title={t('tunnels.reservations.title')} count={reservations.length} flush>
    {#if profiles.reservations?.error_code}
      <div class="card-note">
        <p class="text-secondary">{codeText(profiles.reservations.error_code)}</p>
      </div>
    {/if}
    {#if reservations.length === 0}
      <EmptyState icon="globe" title={t('tunnels.reservations.empty')} />
    {:else}
      <Table label={t('tunnels.reservations.title')}>
        <thead>
          <tr>
            <th>{t('tunnels.reservedIp')}</th>
            <th>{t('tunnels.profile')}</th>
            <th>{t('tunnels.runtime')}</th>
            <th>{t('tunnels.namespace')}</th>
            <th>{t('tunnels.generation')}</th>
            <th>{t('tunnels.reservations.reservedAt')}</th>
          </tr>
        </thead>
        <tbody>
          {#each reservations as hold (hold.id)}
            <tr>
              <td class="text-code" title={hold.id}>{hold.egress_ipv4}</td>
              <td title={hold.profile_id}>{profileName(hold.profile_id)}</td>
              <td title={hold.runtime_id}>{runtimeLabel(hold.runtime_id)}</td>
              <td class="text-code">{hold.namespace}</td>
              <td class="text-code" title={hold.generation}>{shortId(hold.generation, 22)}</td>
              <td><time datetime={hold.reserved_at}>{formatDateTime(hold.reserved_at)}</time></td>
            </tr>
          {/each}
        </tbody>
      </Table>
    {/if}
  </Card>
{/if}

<style>
  .loading {
    display: flex;
    flex-direction: column;
    gap: var(--space-md);
  }

  .observed {
    margin: 0;
    font-size: 12px;
  }

  .grid {
    display: grid;
    grid-template-columns: repeat(auto-fill, minmax(460px, 1fr));
    gap: var(--space-lg);
  }

  .tunnel {
    display: flex;
    flex-direction: column;
    gap: var(--space-md);
  }

  .note {
    margin: 0;
    font-size: 12px;
  }

  .card-note {
    padding: var(--space-md) var(--space-lg);
    border-bottom: 1px solid var(--color-border);
  }
</style>
