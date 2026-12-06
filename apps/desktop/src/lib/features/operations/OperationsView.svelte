<script lang="ts">
  import Button from '$lib/components/buttons/Button.svelte';
  import Card from '$lib/components/data/Card.svelte';
  import Table from '$lib/components/data/Table.svelte';
  import Tabs from '$lib/components/data/Tabs.svelte';
  import Banner from '$lib/components/feedback/Banner.svelte';
  import EmptyState from '$lib/components/feedback/EmptyState.svelte';
  import ErrorBanner from '$lib/components/feedback/ErrorBanner.svelte';
  import Loading from '$lib/components/feedback/Loading.svelte';
  import Badge from '$lib/components/status/Badge.svelte';
  import PageHeader from '$lib/features/PageHeader.svelte';
  import { codeText, operationTone, stepText } from '$lib/features/presentation';
  import { formatDateTime, t } from '$lib/i18n/index.svelte';
  import { operationsState, refreshOperations } from '$lib/state/operations.svelte';
  import { profileName } from '$lib/state/profiles.svelte';
  import { endpointName } from '$lib/state/proxy-endpoints.svelte';
  import { runtimeLabel } from '$lib/state/runtime.svelte';
  import { isActive, isUnfinished, operationStatus, type Operation } from '$lib/types/operations';

  const operationFilter = {
    all: 'all',
    running: 'running',
    completed: 'completed',
    failed: 'failed',
    interrupted: 'interrupted',
    uncertain: 'uncertain'
  } as const;

  type Filter = (typeof operationFilter)[keyof typeof operationFilter];

  const operations = operationsState();

  let filter = $state<Filter>(operationFilter.all);

  const matches: Record<Filter, (op: Operation) => boolean> = {
    [operationFilter.all]: () => true,
    [operationFilter.running]: isActive,
    [operationFilter.completed]: (op) => op.status === operationStatus.succeeded,
    [operationFilter.failed]: (op) => op.status === operationStatus.failed,
    [operationFilter.interrupted]: (op) => op.status === operationStatus.interrupted,
    [operationFilter.uncertain]: (op) => op.status === operationStatus.uncertain
  };

  const filters: Filter[] = Object.values(operationFilter);

  const tabs = $derived(
    filters.map((value) => ({
      value,
      label: t(`operations.filter.${value}`),
      count: operations.items.filter(matches[value]).length
    }))
  );
  const shown = $derived(operations.items.filter(matches[filter]));
  const unfinished = $derived(operations.items.some(isUnfinished));

  function subject(op: Operation): string {
    if (op.endpoint_id) return endpointName(op.endpoint_id);
    if (op.profile_id) return profileName(op.profile_id);
    if (op.runtime_id) return runtimeLabel(op.runtime_id);
    return t('common.empty');
  }
</script>

<PageHeader title={t('operations.title')} description={t('operations.description')}>
  {#snippet actions()}
    <Button icon="refresh" onclick={() => void refreshOperations()}>{t('common.refresh')}</Button>
  {/snippet}
</PageHeader>

{#if operations.error}
  <ErrorBanner error={operations.error} title={t('operations.loadFailed')} />
{/if}

{#if unfinished}
  <Banner tone="warning" title={t('operations.unfinished.title')}>
    {t('operations.unfinished.body')}
  </Banner>
{/if}

{#if !operations.loaded}
  <Card>
    <Loading label={t('operations.loading')} />
  </Card>
{:else}
  <Card flush>
    {#snippet header()}
      <Tabs bind:value={filter} {tabs} label={t('operations.filter.label')} />
    {/snippet}
    {#if shown.length === 0}
      <EmptyState icon="list" title={t('operations.empty')} />
    {:else}
      <Table label={t('operations.title')}>
        <thead>
          <tr>
            <th>{t('operations.kind')}</th>
            <th>{t('operations.subject')}</th>
            <th>{t('operations.status')}</th>
            <th>{t('operations.step')}</th>
            <th>{t('operations.error')}</th>
            <th>{t('operations.created')}</th>
            <th>{t('operations.completed')}</th>
          </tr>
        </thead>
        <tbody>
          <!-- Every operation is rendered and the others collapsed, so the columns keep their widths
               across filters. -->
          {#each operations.items as op (op.id)}
            <tr class:collapsed={!matches[filter](op)} class:last-shown={op === shown.at(-1)}>
              <td title={op.id}>
                {op.stage_role
                  ? t(`profiles.importHop.${op.stage_role}`)
                  : t(`operations.kind.${op.kind}`)}
              </td>
              <td title={op.endpoint_id ?? op.profile_id ?? op.runtime_id}>{subject(op)}</td>
              <td>
                <Badge tone={operationTone(op.status)} busy={isActive(op)}>
                  {t(`operations.status.${op.status}`)}
                </Badge>
              </td>
              <td class="wrap">{stepText(op.step)}</td>
              <td class="wrap error" title={op.error_code}>
                {op.error_code ? codeText(op.error_code) : t('common.empty')}
              </td>
              <td class="wrap"
                ><time datetime={op.created_at}>{formatDateTime(op.created_at)}</time></td
              >
              <td class="wrap">
                {#if op.completed_at}
                  <time datetime={op.completed_at}>{formatDateTime(op.completed_at)}</time>
                {:else}
                  {t('common.empty')}
                {/if}
              </td>
            </tr>
          {/each}
        </tbody>
      </Table>
    {/if}
    {#snippet footer()}
      <p class="text-secondary footnote">
        {t('operations.footnote')}
      </p>
    {/snippet}
  </Card>
{/if}

<style>
  .collapsed {
    visibility: collapse;
  }

  /* Table drops the last row's border, which may be collapsed: the last shown row sits on the footer.
     tr outranks Table's .table td, whatever the stylesheet order. */
  tr.last-shown td {
    border-bottom: 0;
  }

  .error {
    min-width: 12rem;
  }

  .footnote {
    margin: 0;
    font-size: 12px;
  }
</style>
