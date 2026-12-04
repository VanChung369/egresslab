<script lang="ts">
  import CodeBlock from '$lib/components/data/CodeBlock.svelte';
  import KeyValueList from '$lib/components/data/KeyValueList.svelte';
  import CopyButton from '$lib/components/status/CopyButton.svelte';
  import { codeText } from '$lib/features/presentation';
  import { t } from '$lib/i18n/index.svelte';
  import type { ControllerEvent } from '$lib/types/events';

  let { event }: { event: ControllerEvent } = $props();

  const fields = [
    'id',
    'timestamp',
    'level',
    'code',
    'profile_id',
    'runtime_id',
    'endpoint_id',
    'operation_id',
    'reservation_id',
    'error_code'
  ] as const;

  const items = $derived(
    fields.flatMap((field) => {
      const value = event[field];
      if (value === undefined) return [];
      const shown =
        field === 'error_code' && codeText(value) !== value
          ? `${value} · ${codeText(value)}`
          : value;
      return [{ label: t(`activity.field.${field}`), value: shown, mono: field !== 'level' }];
    })
  );

  const json = $derived(JSON.stringify(event, null, 2));
</script>

<div class="details">
  <section>
    <h3 class="text-overline">{t('activity.fields')}</h3>
    <KeyValueList {items} />
  </section>
  <section>
    <div class="json-head">
      <h3 class="text-overline">{t('activity.json')}</h3>
      <CopyButton value={json} />
    </div>
    <CodeBlock>{json}</CodeBlock>
  </section>
</div>

<style>
  .details {
    display: grid;
    grid-template-columns: minmax(0, 1fr) minmax(0, 1fr);
    gap: var(--space-lg);
    padding: var(--space-md) var(--space-lg) var(--space-lg);
    border-bottom: 1px solid var(--color-border);
    background: var(--color-surface-raised);
  }

  section {
    display: flex;
    flex-direction: column;
    gap: var(--space-sm);
    min-width: 0;
  }

  .json-head {
    display: flex;
    align-items: center;
    gap: var(--space-sm);
  }

  @media (max-width: 1100px) {
    .details {
      grid-template-columns: minmax(0, 1fr);
    }
  }
</style>
