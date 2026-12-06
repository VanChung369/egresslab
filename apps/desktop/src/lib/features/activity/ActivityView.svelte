<script module lang="ts">
  // Module state: a pause outlives leaving the page.
  let paused = $state<{ boot: string | null; last: number } | null>(null);
</script>

<script lang="ts">
  import { onMount } from 'svelte';
  import Button from '$lib/components/buttons/Button.svelte';
  import Card from '$lib/components/data/Card.svelte';
  import Tabs from '$lib/components/data/Tabs.svelte';
  import Banner from '$lib/components/feedback/Banner.svelte';
  import EmptyState from '$lib/components/feedback/EmptyState.svelte';
  import ErrorBanner from '$lib/components/feedback/ErrorBanner.svelte';
  import Loading from '$lib/components/feedback/Loading.svelte';
  import Icon from '$lib/components/icons/Icon.svelte';
  import Chip from '$lib/components/inputs/Chip.svelte';
  import SearchInput from '$lib/components/inputs/SearchInput.svelte';
  import SegmentedControl from '$lib/components/inputs/SegmentedControl.svelte';
  import Select from '$lib/components/inputs/Select.svelte';
  import Badge from '$lib/components/status/Badge.svelte';
  import StatusDot from '$lib/components/status/StatusDot.svelte';
  import { apiConfig } from '$lib/api/config';
  import PageHeader from '$lib/features/PageHeader.svelte';
  import {
    eventComponent,
    eventComponents,
    eventText,
    levelTone,
    sameDay,
    shortDate,
    subjectText,
    timeWithMilliseconds
  } from '$lib/features/observability';
  import { t } from '$lib/i18n/index.svelte';
  import { currentTime } from '$lib/state/clock.svelte';
  import { eventSequence, eventsState, refreshEvents } from '$lib/state/events.svelte';
  import { diagnostics } from '$lib/state/observability.svelte';
  import { startPolling } from '$lib/state/polling';
  import type { ControllerEvent, EventLevel } from '$lib/types/events';
  import DiagnosticsPanel from './DiagnosticsPanel.svelte';
  import EventDetails from './EventDetails.svelte';

  type Tab = 'events' | 'diagnostics';
  type Severity = 'all' | EventLevel;
  type Component = 'all' | 'other' | (typeof eventComponents)[number];
  type Range = 'quarter' | 'hour' | 'day';

  const minute = 60_000;
  const rangeMs: Record<Range, number> = {
    quarter: 15 * minute,
    hour: 60 * minute,
    day: 1440 * minute
  };
  const severityKey = {
    all: 'activity.severity.all',
    info: 'activity.severity.info',
    warning: 'activity.severity.warning',
    error: 'activity.severity.error'
  } as const;
  const severityIcon = {
    all: 'list',
    info: 'info',
    warning: 'alert-triangle',
    error: 'x-circle'
  } as const;
  const severities: Severity[] = ['all', 'error', 'warning', 'info'];

  const events = eventsState();

  let tab = $state<Tab>('events');
  let search = $state('');
  let severity = $state<Severity>('all');
  let component = $state<Component>('all');
  let range = $state<Range>('day');
  // Event IDs restart with the controller: what was expanded belongs to its boot.
  let open = $state<{ boot: string | null; ids: string[] }>({ boot: null, ids: [] });
  const openIds = $derived(open.boot === events.bootId ? open.ids : []);

  onMount(() => startPolling(refreshEvents, apiConfig.eventsPollMs));

  $effect(() => {
    if (tab === 'diagnostics') void diagnostics.refresh();
  });

  // While paused the list keeps what it showed; what arrives meanwhile waits behind the bar.
  const listed = $derived.by(() => {
    if (!paused) return events.items;
    if (paused.boot !== events.bootId) return [];
    const last = paused.last;
    return events.items.filter((event) => eventSequence(event) <= last);
  });
  const arrived = $derived(paused ? events.items.length - listed.length : 0);

  const tabs = $derived([
    { value: 'events' as const, label: t('activity.tab.events') },
    { value: 'diagnostics' as const, label: t('activity.tab.diagnostics') }
  ]);

  const componentOptions = $derived([
    { value: 'all' as Component, label: t('activity.component.all') },
    ...eventComponents.map((value) => ({
      value: value as Component,
      label: t(`activity.component.${value}`)
    })),
    { value: 'other' as Component, label: t('activity.component.other') }
  ]);

  const rangeOptions = $derived([
    { value: 'quarter' as Range, label: t('activity.range.quarter') },
    { value: 'hour' as Range, label: t('activity.range.hour') },
    { value: 'day' as Range, label: t('activity.range.day') }
  ]);

  function matchesSearch(event: ControllerEvent, needle: string): boolean {
    if (!needle) return true;
    const haystack = [
      event.code,
      event.id,
      event.profile_id,
      event.runtime_id,
      event.endpoint_id,
      event.operation_id,
      event.reservation_id,
      event.error_code,
      eventText(event.code),
      // The names the rows show for the IDs.
      subjectText(event)
    ];
    return haystack.some((value) => value?.toLowerCase().includes(needle));
  }

  function matchesComponent(event: ControllerEvent): boolean {
    if (component === 'all') return true;
    const found = eventComponent(event.code);
    return component === 'other' ? found === undefined : found === component;
  }

  // Everything but the severity, so that each chip counts what choosing it would show.
  const scoped = $derived.by(() => {
    const from = currentTime() - rangeMs[range];
    const needle = search.trim().toLowerCase();
    return listed.filter(
      (event) =>
        Date.parse(event.timestamp) >= from &&
        matchesComponent(event) &&
        matchesSearch(event, needle)
    );
  });

  const counts = $derived(
    Object.fromEntries(
      severities.map((level) => [
        level,
        level === 'all' ? scoped.length : scoped.filter((event) => event.level === level).length
      ])
    ) as Record<Severity, number>
  );

  const shown = $derived(
    scoped.filter((event) => severity === 'all' || event.level === severity).reverse()
  );

  function togglePause(): void {
    paused = paused ? null : { boot: events.bootId, last: events.lastId };
  }

  function toggle(id: string): void {
    const ids = openIds.includes(id) ? openIds.filter((item) => item !== id) : [...openIds, id];
    open = { boot: events.bootId, ids };
  }

  // Local midnight: it changes once a day, not on each clock tick, so the rows' times are not
  // formatted again every few seconds.
  const today = $derived(new Date(currentTime()).setHours(0, 0, 0, 0));
  const dated = $derived(shown.some((event) => !sameDay(event.timestamp, today)));
</script>

<PageHeader title={t('activity.title')} description={t('activity.description')}>
  {#snippet actions()}
    {#if tab === 'events'}
      <span class="live" role="status">
        <StatusDot
          tone={paused ? 'neutral' : events.error ? 'warning' : 'success'}
          pulse={!paused && !events.error}
        />
        {paused
          ? t('activity.pausedState')
          : events.error
            ? t('activity.notLive')
            : t('activity.live')}
      </span>
      <Button icon={paused ? 'play' : 'pause'} data-test="pause" onclick={togglePause}>
        {paused ? t('activity.resume') : t('activity.pause')}
      </Button>
    {:else}
      <Button icon="refresh" onclick={() => void diagnostics.refresh()}>
        {t('common.refresh')}
      </Button>
    {/if}
  {/snippet}
</PageHeader>

<Card flush>
  {#snippet header()}
    <Tabs bind:value={tab} {tabs} label={t('activity.tabs')} />
  {/snippet}

  {#if tab === 'diagnostics'}
    <DiagnosticsPanel />
  {:else}
    <div class="toolbar">
      <div class="search">
        <SearchInput
          bind:value={search}
          placeholder={t('activity.search')}
          aria-label={t('activity.search')}
        />
      </div>
      <div class="chips" role="group" aria-label={t('activity.severity')}>
        {#each severities as level (level)}
          <Chip
            selected={severity === level}
            count={counts[level]}
            onclick={() => (severity = level)}
          >
            <span class="chip-ic {level}">
              <Icon name={severityIcon[level]} size={14} />
            </span>
            {t(severityKey[level])}
          </Chip>
        {/each}
      </div>
      <Select
        compact
        bind:value={component}
        options={componentOptions}
        aria-label={t('activity.component')}
      />
      <SegmentedControl bind:value={range} options={rangeOptions} label={t('activity.range')} />
      <span class="count text-secondary">
        {t('activity.count', { shown: shown.length, total: listed.length })}
      </span>
    </div>

    {#if events.error || events.truncated || arrived > 0}
      <div class="notices">
        {#if events.error}
          <ErrorBanner error={events.error} title={t('activity.loadFailed')} />
        {/if}
        {#if events.truncated}
          <Banner tone="warning" title={t('activity.truncated')} />
        {/if}
        {#if arrived > 0}
          <Banner tone="info" icon="bell" title={t('activity.newWhilePaused', { count: arrived })}>
            {#snippet actions()}
              <Button size="sm" icon="play" onclick={() => (paused = null)}>
                {t('activity.showNew')}
              </Button>
            {/snippet}
          </Banner>
        {/if}
      </div>
    {/if}

    {#if !events.loaded}
      <div class="loading"><Loading label={t('activity.loading')} /></div>
    {:else if listed.length === 0}
      {#if !events.error}
        <EmptyState icon="file" title={t('activity.noEvents')} />
      {/if}
    {:else if shown.length === 0}
      <EmptyState icon="search" title={t('activity.empty')} />
    {:else}
      <div class="log" class:dated role="list" aria-label={t('activity.title')}>
        <div class="log-head text-label" aria-hidden="true">
          <span>{t('activity.time')}</span>
          <span>{t('activity.level')}</span>
          <span>{t('activity.componentColumn')}</span>
          <span>{t('activity.message')}</span>
        </div>
        {#each shown as event (event.id)}
          {@const expanded = openIds.includes(event.id)}
          {@const found = eventComponent(event.code)}
          {@const subject = subjectText(event)}
          <div role="listitem">
            <button
              type="button"
              class="log-row"
              class:open={expanded}
              aria-expanded={expanded}
              onclick={() => toggle(event.id)}
            >
              <time class="text-code-small" datetime={event.timestamp}>
                {sameDay(event.timestamp, today)
                  ? timeWithMilliseconds(event.timestamp)
                  : `${shortDate(event.timestamp)} ${timeWithMilliseconds(event.timestamp)}`}
              </time>
              <span class="sev-label {levelTone[event.level]}">
                <Icon name={severityIcon[event.level]} size={13} />
                {t(`observe.level.${event.level}`)}
              </span>
              <span class="text-secondary">
                {found ? t(`activity.component.${found}`) : t('activity.component.other')}
              </span>
              <span class="message">
                <span class="text-truncate">{eventText(event.code)}</span>
                {#if subject}
                  <span class="subject text-secondary text-truncate">{subject}</span>
                {/if}
                {#if event.error_code}
                  <span class="text-code-small error">{event.error_code}</span>
                {/if}
              </span>
              <span class="chevron" class:turned={expanded}>
                <Icon name="chevron-right" size={14} />
              </span>
            </button>
            {#if expanded}
              <EventDetails {event} />
            {/if}
          </div>
        {/each}
      </div>
    {/if}
  {/if}

  {#snippet footer()}
    <p class="text-secondary footnote">
      {tab === 'events' ? t('activity.footnote') : t('diagnostics.note')}
    </p>
  {/snippet}
</Card>

<style>
  .live {
    display: inline-flex;
    align-items: center;
    gap: 6px;
    align-self: center;
    color: var(--color-text-secondary);
    font-size: 12px;
  }

  .toolbar {
    display: flex;
    flex-wrap: wrap;
    align-items: center;
    gap: var(--space-sm) var(--space-md);
    padding: var(--space-md) var(--space-lg);
    border-bottom: 1px solid var(--color-border);
  }

  .search {
    flex: 1 1 220px;
    max-width: 320px;
  }

  .chips {
    display: flex;
    flex-wrap: wrap;
    gap: var(--space-xs);
  }

  .chip-ic {
    display: inline-grid;
    color: var(--color-text-muted);
  }

  .chip-ic.error {
    color: var(--color-critical);
  }

  .chip-ic.warning {
    color: var(--color-warning);
  }

  .chip-ic.info {
    color: var(--color-accent);
  }

  .sev-label {
    display: inline-flex;
    align-items: center;
    gap: 5px;
    font-family: var(--font-mono);
    font-size: 11px;
    font-weight: 600;
    letter-spacing: 0.04em;
    text-transform: uppercase;
  }

  .sev-label.critical {
    color: var(--color-critical);
  }

  .sev-label.warning {
    color: var(--color-warning);
  }

  .sev-label.accent {
    color: var(--color-accent);
  }

  .sev-label.neutral {
    color: var(--color-text-muted);
  }

  .count {
    margin-left: auto;
    font-size: 12px;
    font-variant-numeric: tabular-nums;
  }

  .notices {
    display: flex;
    flex-direction: column;
    gap: var(--space-sm);
    padding: var(--space-md) var(--space-lg);
    border-bottom: 1px solid var(--color-border);
  }

  .loading {
    padding: var(--space-lg);
  }

  .log {
    display: flex;
    flex-direction: column;
    max-height: 68vh;
    overflow: auto;
  }

  .log-head,
  .log-row {
    display: grid;
    grid-template-columns: 104px 96px 112px minmax(0, 1fr) 24px;
    gap: var(--space-md);
    align-items: center;
    padding: 0 var(--space-lg);
  }

  .dated .log-head,
  .dated .log-row {
    grid-template-columns: 148px 96px 112px minmax(0, 1fr) 24px;
  }

  .log-head {
    position: sticky;
    top: 0;
    z-index: 1;
    height: 34px;
    border-bottom: 1px solid var(--color-border);
    background: var(--color-surface);
  }

  .log-row {
    width: 100%;
    min-height: 38px;
    border: 0;
    border-bottom: 1px solid var(--color-border);
    background: transparent;
    color: var(--color-text);
    font-size: 12.5px;
    text-align: left;
    cursor: pointer;
  }

  .log-row:hover {
    background: var(--color-hover);
  }

  .log-row.open {
    background: var(--color-surface-raised);
  }

  .log-row:focus-visible {
    box-shadow: var(--focus-ring-inset);
  }

  .message {
    display: flex;
    align-items: baseline;
    gap: var(--space-sm);
    min-width: 0;
  }

  .subject {
    flex: 0 1 auto;
  }

  .error {
    flex: none;
    color: var(--color-critical);
  }

  .chevron {
    display: grid;
    place-items: center;
    color: var(--color-text-muted);
    transition: transform var(--duration-fast);
  }

  .turned {
    transform: rotate(90deg);
  }

  .footnote {
    margin: 0;
    font-size: 12px;
  }
</style>
