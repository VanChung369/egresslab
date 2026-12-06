<script lang="ts">
  import Button from '$lib/components/buttons/Button.svelte';
  import Card from '$lib/components/data/Card.svelte';
  import KeyValueList from '$lib/components/data/KeyValueList.svelte';
  import Table from '$lib/components/data/Table.svelte';
  import EmptyState from '$lib/components/feedback/EmptyState.svelte';
  import Loading from '$lib/components/feedback/Loading.svelte';
  import Lifecycle from '$lib/components/patterns/Lifecycle.svelte';
  import { lifecycleState, type LifecycleState } from '$lib/components/patterns/lifecycle';
  import Badge from '$lib/components/status/Badge.svelte';
  import PageHeader from '$lib/features/PageHeader.svelte';
  import RoutesNotice from '$lib/features/RoutesNotice.svelte';
  import { codeText, idLength, routeTone, shortId } from '$lib/features/presentation';
  import { formatDateTime, t } from '$lib/i18n/index.svelte';
  import { activeOperation } from '$lib/state/operations.svelte';
  import {
    profileName,
    profileRoute,
    profilesState,
    readRoutes,
    refreshProfiles,
    routeStateOf,
    type ProfileRoute
  } from '$lib/state/profiles.svelte';
  import { runtimeLabel } from '$lib/state/runtime.svelte';
  import { labState, routeState, type ManagedTunnel } from '$lib/types/routes';

  const profiles = profilesState();

  // Only a fresh, readable view is listed: an old one could show a route that is gone.
  const routes = $derived(readRoutes());
  // In the profiles' own order, as the other screens list them.
  const rank = $derived(new Map(profiles.profiles.map((profile, index) => [profile.id, index])));
  const byProfile = (a: { profile_id: string }, b: { profile_id: string }) =>
    (rank.get(a.profile_id) ?? Infinity) - (rank.get(b.profile_id) ?? Infinity);
  const tunnels = $derived(
    (routes?.tunnels ?? [])
      .filter((tunnel) => tunnel.state !== routeState.disconnected)
      .sort(byProfile)
  );
  const reservations = $derived([...(routes?.reservations ?? [])].sort(byProfile));

  function lifecycle(tunnel: ManagedTunnel, route: ProfileRoute) {
    const reached = [
      tunnel.lab_state !== undefined,
      tunnel.lab_state === labState.tunnelConfigured,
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
      let state: LifecycleState = lifecycleState.pending;
      if (reached[index]) state = lifecycleState.done;
      else if (index === next)
        state = busy
          ? lifecycleState.current
          : routeStateOf(tunnel.profile_id) === routeState.attention
            ? lifecycleState.failed
            : lifecycleState.pending;
      return { label, state };
    });
  }
</script>

<PageHeader title={t('tunnels.title')} description={t('tunnels.description')}>
  {#snippet actions()}
    <Button icon="refresh" onclick={() => void refreshProfiles()}>{t('common.refresh')}</Button>
  {/snippet}
</PageHeader>

<RoutesNotice />

{#if !profiles.loaded}
  <Card>
    <Loading label={t('tunnels.loading')} />
  </Card>
{:else}
  <p class="text-secondary observed">
    {#if profiles.routes?.observed_at}
      {t('tunnels.observedAt', { time: formatDateTime(profiles.routes.observed_at) })}
    {:else}
      {t('tunnels.notObserved')}
    {/if}
  </p>

  {#if !routes}
    <Card>
      <EmptyState icon="network" title={t('tunnels.unread')} />
    </Card>
  {:else if tunnels.length === 0}
    <Card>
      <EmptyState icon="network" title={t('tunnels.empty')} />
    </Card>
  {:else}
    <div class="grid">
      {#each tunnels as tunnel (tunnel.profile_id)}
        {@const route = profileRoute(tunnel.profile_id)}
        {@const state = routeStateOf(tunnel.profile_id)}
        <Card title={profileName(tunnel.profile_id)}>
          {#snippet actions()}
            <Badge tone={routeTone[state]}>{t(`routes.state.${state}`)}</Badge>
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
                  value: tunnel.generation
                    ? shortId(tunnel.generation, idLength.generation)
                    : t('common.empty'),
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

  <Card
    title={t('tunnels.reservations.title')}
    count={routes ? reservations.length : undefined}
    flush
  >
    {#if !routes}
      <EmptyState icon="globe" title={t('tunnels.unread')} />
    {:else if reservations.length === 0}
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
              <td class="text-code" title={hold.generation}
                >{shortId(hold.generation, idLength.generation)}</td
              >
              <td><time datetime={hold.reserved_at}>{formatDateTime(hold.reserved_at)}</time></td>
            </tr>
          {/each}
        </tbody>
      </Table>
    {/if}
  </Card>
{/if}

<style>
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
</style>
