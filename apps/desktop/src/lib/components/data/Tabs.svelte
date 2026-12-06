<script lang="ts" generics="T extends string">
  type Tab = { value: T; label: string; count?: number };

  let {
    value = $bindable(),
    tabs,
    label,
    onchange
  }: {
    value: T;
    tabs: readonly Tab[];
    label: string;
    onchange?: (value: T) => void;
  } = $props();

  let list = $state<HTMLDivElement>();

  function select(next: T): void {
    value = next;
    onchange?.(next);
  }

  function onkeydown(event: KeyboardEvent): void {
    const index = tabs.findIndex((tab) => tab.value === value);
    let next = index;
    if (event.key === 'ArrowRight') next = (index + 1) % tabs.length;
    else if (event.key === 'ArrowLeft') next = (index - 1 + tabs.length) % tabs.length;
    else if (event.key === 'Home') next = 0;
    else if (event.key === 'End') next = tabs.length - 1;
    else return;
    event.preventDefault();
    select(tabs[next].value);
    list?.querySelectorAll<HTMLButtonElement>('[role="tab"]')[next]?.focus();
  }
</script>

<div class="tabs" role="tablist" aria-label={label} tabindex="-1" bind:this={list} {onkeydown}>
  {#each tabs as tab (tab.value)}
    <button
      type="button"
      role="tab"
      class="tab"
      class:on={tab.value === value}
      aria-selected={tab.value === value}
      tabindex={tab.value === value ? 0 : -1}
      onclick={() => select(tab.value)}
    >
      {tab.label}
      {#if tab.count !== undefined}
        <span class="count">{tab.count}</span>
      {/if}
    </button>
  {/each}
</div>

<style>
  .tabs {
    display: flex;
    width: 100%;
    gap: 4px;
    overflow-x: auto;
    overflow-y: hidden;
    box-shadow: inset 0 -1px 0 var(--color-border);
  }

  .tab {
    position: relative;
    display: inline-flex;
    align-items: center;
    gap: 6px;
    height: 38px;
    padding: 0 10px;
    border: 0;
    border-radius: 6px 6px 0 0;
    background: transparent;
    color: var(--color-text-secondary);
    font-size: 13px;
    font-weight: 500;
    white-space: nowrap;
    cursor: pointer;
    transition: color var(--duration-fast);
  }

  .tab:hover,
  .on {
    color: var(--color-text);
  }

  .tab:focus-visible {
    box-shadow: var(--focus-ring-inset);
  }

  .on::after {
    content: '';
    position: absolute;
    left: 8px;
    right: 8px;
    bottom: 0;
    height: 2px;
    border-radius: 2px 2px 0 0;
    background: var(--color-accent);
  }

  .count {
    display: inline-flex;
    align-items: center;
    justify-content: center;
    min-width: 18px;
    height: 18px;
    padding: 0 5px;
    border-radius: var(--radius-pill);
    background: var(--color-surface-sunken);
    font-family: var(--font-mono);
    font-size: 11px;
    line-height: 1;
    color: var(--color-text-muted);
    font-variant-numeric: tabular-nums;
    transition:
      background var(--duration-fast),
      color var(--duration-fast);
  }

  .on .count {
    background: var(--color-accent-background);
    color: var(--color-accent-text);
  }
</style>
