<script lang="ts" generics="T extends string">
  import { tick } from 'svelte';
  import type { HTMLButtonAttributes } from 'svelte/elements';
  import Icon from '$lib/components/icons/Icon.svelte';
  import type { IconName } from '$lib/components/icons';
  import { t } from '$lib/i18n/index.svelte';
  import { pushLayer } from '$lib/components/overlays/layers';

  type Option<V extends string> = {
    value: V;
    label: string;
    description?: string;
    icon?: IconName;
    disabled?: boolean;
  };

  type Props = Pick<
    HTMLButtonAttributes,
    'id' | 'disabled' | 'aria-label' | 'aria-labelledby' | 'aria-describedby' | 'aria-invalid'
  > & {
    value?: T;
    options: readonly Option<T>[];
    compact?: boolean;
    placeholder?: string;
    onchange?: (value: T) => void;
  };

  let {
    value = $bindable(),
    options,
    compact = false,
    placeholder,
    disabled,
    onchange,
    ...attrs
  }: Props = $props();
  const uid = $props.id();
  const listId = `${uid}-options`;
  const optionId = (key: T) => `${uid}-${encodeURIComponent(key)}`;
  const selected = $derived(options.find((option) => option.value === value));
  const available = $derived(options.filter((option) => !option.disabled));

  let trigger = $state<HTMLButtonElement>();
  let panel = $state<HTMLDivElement>();
  let open = $state(false);
  let active = $state<T>();
  let search = '';
  let lastKey = 0;

  function show(initial?: T): void {
    if (disabled || !available.length) return;
    active =
      initial ?? available.find((option) => option.value === value)?.value ?? available[0].value;
    open = true;
  }

  function close(): void {
    open = false;
    search = '';
  }

  function choose(option?: Option<T>): void {
    if (!option || option.disabled) return;
    value = option.value;
    close();
    onchange?.(option.value);
  }

  function position(): void {
    if (!trigger || !panel) return;
    const rect = trigger.getBoundingClientRect();
    const scale = panel.currentCSSZoom || 1;
    const below = window.innerHeight - rect.bottom - 12;
    const above = rect.top - 12;
    const flip = below < Math.min(240, panel.scrollHeight) * scale && above > below;
    const width = Math.min(Math.max(rect.width, 176 * scale), window.innerWidth - 16);
    panel.style.width = `${width / scale}px`;
    panel.style.left = `${Math.max(8, Math.min(rect.left, window.innerWidth - width - 8)) / scale}px`;
    panel.style.maxHeight = `${Math.max(0, Math.min((flip ? above : below) / scale, 280))}px`;
    panel.style.top = flip ? 'auto' : `${(rect.bottom + 4) / scale}px`;
    panel.style.bottom = flip ? `${(window.innerHeight - rect.top + 4) / scale}px` : 'auto';
  }

  $effect(() => {
    if (!open || !panel) return;
    const menu = panel;
    if (typeof menu.showPopover === 'function') menu.showPopover();
    position();
    const release = pushLayer(close);
    function outside(event: PointerEvent): void {
      const target = event.target as Node;
      if (!trigger?.contains(target) && !menu.contains(target)) close();
    }
    window.addEventListener('pointerdown', outside);
    window.addEventListener('resize', position);
    window.addEventListener('scroll', position, true);
    return () => {
      release();
      window.removeEventListener('pointerdown', outside);
      window.removeEventListener('resize', position);
      window.removeEventListener('scroll', position, true);
      if (typeof menu.hidePopover === 'function') menu.hidePopover();
    };
  });

  $effect(() => {
    if (open && (disabled || !available.length)) close();
  });

  $effect(() => {
    if (!open || active === undefined) return;
    const id = optionId(active);
    void tick().then(() => document.getElementById(id)?.scrollIntoView({ block: 'nearest' }));
  });

  function onkeydown(event: KeyboardEvent): void {
    const index = available.findIndex((option) => option.value === active);
    const key = event.key;
    if (key === 'Tab' || key === 'Escape') {
      if (!open) return;
      if (key === 'Escape') {
        event.preventDefault();
        event.stopPropagation();
      }
      close();
      return;
    }
    if (key === 'Enter' || key === ' ') {
      event.preventDefault();
      if (open) choose(available[index]);
      else show();
      return;
    }
    const first = available[0];
    const last = available.at(-1);
    if (key === 'Home' || key === 'End' || key === 'ArrowUp' || key === 'ArrowDown') {
      event.preventDefault();
      if (key === 'Home') show(first?.value);
      else if (key === 'End') show(last?.value);
      else if (!open)
        show(
          available.find((option) => option.value === value)?.value ??
            (key === 'ArrowDown' ? first?.value : last?.value)
        );
      else {
        const next =
          key === 'ArrowDown' ? Math.min(index + 1, available.length - 1) : Math.max(index - 1, 0);
        active = available[next]?.value;
      }
      return;
    }
    if (key.length !== 1 || event.ctrlKey || event.altKey || event.metaKey) return;
    const letter = key.toLocaleLowerCase();
    const now = Date.now();
    search = now - lastKey > 650 ? letter : search + letter;
    lastKey = now;
    const repeat = [...search].every((character) => character === letter);
    const prefix = repeat ? letter : search;
    const ordered = repeat
      ? [...available.slice(index + 1), ...available.slice(0, index + 1)]
      : available;
    const match = ordered.find((option) => option.label.toLocaleLowerCase().startsWith(prefix));
    if (match) {
      event.preventDefault();
      show(match.value);
    }
  }
</script>

<button
  {...attrs}
  type="button"
  role="combobox"
  class="select"
  class:compact
  aria-expanded={open}
  aria-controls={open ? listId : undefined}
  aria-activedescendant={open && active !== undefined ? optionId(active) : undefined}
  disabled={disabled || !available.length}
  bind:this={trigger}
  onclick={() => (open ? close() : show())}
  onblur={close}
  {onkeydown}
>
  {#if selected?.icon}<Icon name={selected.icon} size={14} />{/if}
  <span class="selection">{selected?.label ?? placeholder ?? t('common.select')}</span>
  <Icon name="chevron-down" size={14} />
</button>

{#if open}
  <div
    bind:this={panel}
    id={listId}
    popover="manual"
    role="listbox"
    aria-label={attrs['aria-label'] ?? placeholder ?? t('common.select')}
    class="list"
  >
    {#each options as option (option.value)}
      <button
        type="button"
        tabindex="-1"
        id={optionId(option.value)}
        class="option"
        class:active={option.value === active}
        role="option"
        aria-selected={option.value === value}
        aria-disabled={option.disabled || undefined}
        onpointermove={() => {
          if (!option.disabled) active = option.value;
        }}
        onmousedown={(event) => event.preventDefault()}
        onclick={() => choose(option)}
      >
        {#if option.icon}<Icon name={option.icon} size={15} />{/if}
        <span class="option-text">
          <span>{option.label}</span>
          {#if option.description}<span class="text-caption">{option.description}</span>{/if}
        </span>
        {#if option.value === value}<Icon name="check" size={14} />{/if}
      </button>
    {/each}
  </div>
{/if}

<style>
  .select {
    display: inline-flex;
    align-items: center;
    gap: 8px;
    min-width: 0;
    height: 32px;
    padding: 0 9px 0 10px;
    border: 1px solid var(--color-border-strong);
    border-radius: var(--radius-control);
    background: var(--color-surface-sunken);
    color: var(--color-text-secondary);
    text-align: left;
    cursor: pointer;
  }

  .selection {
    flex: 1;
    min-width: 0;
    overflow: hidden;
    color: var(--color-text);
    text-overflow: ellipsis;
    white-space: nowrap;
  }

  .select:hover,
  .select[aria-expanded='true'] {
    border-color: var(--color-accent-border);
    background: var(--color-surface-raised);
  }

  .select[aria-invalid='true'] {
    border-color: var(--color-critical);
  }
  .select:disabled {
    opacity: 0.55;
    cursor: not-allowed;
  }
  .compact {
    height: 28px;
    font-size: 12px;
  }

  .list {
    position: fixed;
    inset: auto;
    z-index: var(--layer-menu);
    margin: 0;
    padding: 4px;
    overflow: auto;
    overscroll-behavior: contain;
    border: 1px solid var(--color-border-strong);
    border-radius: var(--radius-node);
    background: var(--color-surface-raised);
    color: var(--color-text);
    box-shadow: var(--shadow-floating);
  }

  .option {
    display: flex;
    align-items: center;
    gap: 8px;
    min-height: 32px;
    width: 100%;
    padding: 6px 8px;
    border: 0;
    border-radius: 6px;
    background: transparent;
    color: inherit;
    text-align: left;
    cursor: pointer;
  }

  .option[aria-selected='true'] {
    color: var(--color-accent);
  }
  .option.active {
    background: var(--color-accent-background);
  }
  .option[aria-disabled='true'] {
    color: var(--color-text-muted);
    cursor: not-allowed;
  }
  .option-text {
    display: grid;
    flex: 1;
    min-width: 0;
    gap: 2px;
    overflow-wrap: anywhere;
  }
</style>
