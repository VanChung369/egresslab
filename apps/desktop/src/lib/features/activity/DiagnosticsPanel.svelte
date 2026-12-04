<script lang="ts">
  import KeyValueList from '$lib/components/data/KeyValueList.svelte';
  import ErrorBanner from '$lib/components/feedback/ErrorBanner.svelte';
  import Skeleton from '$lib/components/feedback/Skeleton.svelte';
  import CopyButton from '$lib/components/status/CopyButton.svelte';
  import { codeText } from '$lib/features/presentation';
  import { formatDateTime, hasMessage, t } from '$lib/i18n/index.svelte';
  import { diagnostics } from '$lib/state/observability.svelte';
  import { profileName } from '$lib/state/profiles.svelte';
  import { runtimeLabel } from '$lib/state/runtime.svelte';

  const read = diagnostics.state;

  const yesNo = (value: boolean) => (value ? t('diagnostics.yes') : t('diagnostics.no'));
  const when = (value: string | undefined) =>
    value ? formatDateTime(value) : t('diagnostics.never');
  const code = (value: string | undefined) =>
    value ? `${value} · ${codeText(value)}` : t('diagnostics.none');

  function labelled(prefix: string, value: string): string {
    const key = `${prefix}.${value}`;
    return hasMessage(key) ? t(key) : value;
  }

  const groups = $derived.by(() => {
    const view = read.view;
    if (!view) return [];
    const { controller, routes, operations, endpoints, collector, events } = view;
    return [
      {
        title: t('diagnostics.controller'),
        items: [
          { label: t('diagnostics.version'), value: controller.version, mono: true },
          { label: t('diagnostics.goVersion'), value: controller.go_version, mono: true },
          {
            label: t('diagnostics.platform'),
            value: `${controller.os}/${controller.arch}`,
            mono: true
          },
          { label: t('diagnostics.pid'), value: String(controller.pid), mono: true },
          { label: t('diagnostics.startedAt'), value: formatDateTime(controller.started_at) },
          {
            label: t('diagnostics.helperInterface'),
            value: String(controller.helper_interface),
            mono: true
          }
        ]
      },
      {
        title: t('diagnostics.runtimes'),
        items: [
          { label: t('diagnostics.observedAt'), value: when(view.runtimes.observed_at) },
          ...(view.runtimes.error_code
            ? [{ label: t('diagnostics.errorCode'), value: code(view.runtimes.error_code) }]
            : []),
          ...view.runtimes.runtimes.map((runtime) => ({
            key: `runtime:${runtime.id}`,
            label: runtimeLabel(runtime.id),
            value: labelled('runtimes.status', runtime.status)
          }))
        ]
      },
      {
        title: t('diagnostics.routes'),
        items: [
          { label: t('diagnostics.observedAt'), value: when(routes.observed_at) },
          { label: t('diagnostics.errorCode'), value: code(routes.error_code) },
          { label: t('diagnostics.journalErrorCode'), value: code(routes.journal_error_code) },
          { label: t('diagnostics.holds'), value: String(routes.holds) },
          ...routes.routes.map((route) => ({
            key: `profile:${route.profile_id}`,
            label: profileName(route.profile_id),
            value:
              labelled('routes.state', route.state) +
              (route.error_code ? ` · ${route.error_code}` : '')
          }))
        ]
      },
      {
        title: t('diagnostics.operations'),
        items: [
          { label: t('diagnostics.available'), value: yesNo(operations.available) },
          { label: t('diagnostics.active'), value: yesNo(operations.active) }
        ]
      },
      {
        title: t('diagnostics.endpoints'),
        items: (
          [
            'starting',
            'serving',
            'stopping',
            'faulted',
            'profiles',
            'recovering',
            'supervisors'
          ] as const
        ).map((key) => ({ label: t(`diagnostics.${key}`), value: String(endpoints[key]) }))
      },
      {
        title: t('diagnostics.collector'),
        items: [
          { label: t('diagnostics.lastSampledAt'), value: when(collector.last_sampled_at) },
          { label: t('diagnostics.rounds'), value: String(collector.rounds) },
          {
            label: t('diagnostics.series'),
            value: t('diagnostics.seriesValue', {
              live: collector.live_series,
              ended: collector.ended_series
            })
          },
          {
            label: t('diagnostics.interval'),
            value: t('diagnostics.intervalValue', { ms: collector.interval_ms })
          }
        ]
      },
      {
        title: t('diagnostics.events'),
        items: [
          { label: t('diagnostics.bootId'), value: events.boot_id, mono: true },
          {
            label: t('diagnostics.kept'),
            value: t('diagnostics.keptValue', { kept: events.kept, capacity: events.capacity })
          },
          { label: t('diagnostics.dropped'), value: String(events.dropped) },
          { label: t('diagnostics.lastId'), value: String(events.last_id), mono: true },
          { label: t('diagnostics.ipHistory'), value: String(view.ip_history) }
        ]
      }
    ];
  });

  const json = $derived(read.view ? JSON.stringify(read.view, null, 2) : '');
</script>

<div class="panel">
  {#if read.error}
    <ErrorBanner error={read.error} title={t('diagnostics.loadFailed')} />
  {:else if !read.view}
    <div class="loading" role="status" aria-label={t('diagnostics.loading')}>
      <Skeleton width="40%" />
      <Skeleton />
    </div>
  {:else}
    <div class="copy">
      <span class="text-label">{t('diagnostics.copy')}</span>
      <CopyButton value={json} />
    </div>
    <div class="groups">
      {#each groups as group (group.title)}
        <section class="group">
          <h3 class="text-overline">{group.title}</h3>
          <KeyValueList items={group.items} />
        </section>
      {/each}
    </div>
  {/if}
</div>

<style>
  .panel {
    display: flex;
    flex-direction: column;
    gap: var(--space-lg);
    padding: var(--space-lg);
  }

  .loading {
    display: flex;
    flex-direction: column;
    gap: var(--space-md);
  }

  .copy {
    display: flex;
    align-items: center;
    justify-content: flex-end;
    gap: var(--space-xs);
  }

  .groups {
    display: grid;
    grid-template-columns: repeat(auto-fill, minmax(min(340px, 100%), 1fr));
    gap: var(--space-lg);
  }

  .group {
    display: flex;
    flex-direction: column;
    gap: var(--space-sm);
    padding: var(--space-md) var(--space-lg) var(--space-lg);
    border-radius: var(--radius-node);
    border: 1px solid var(--color-border);
    background: var(--color-surface-raised);
  }
</style>
