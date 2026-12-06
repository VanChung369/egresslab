<script lang="ts">
  import { onDestroy, onMount, tick } from 'svelte';
  import {
    computeTooltipPosition,
    findOverflowTooltip,
    type OverflowTooltipMatch,
    type TooltipPosition
  } from './overflow-tooltip';

  const HOVER_DELAY_MS = 120;

  let active = $state<OverflowTooltipMatch | null>(null);
  let position = $state<TooltipPosition>({ left: -9999, top: -9999, placement: 'top' });
  let tipEl = $state<HTMLDivElement>();

  const stashedTitles = new WeakMap<HTMLElement, string>();
  let stashedList: { el: HTMLElement; title: string }[] = [];
  let pendingTimer: number | undefined;
  let pendingElement: HTMLElement | null = null;

  function restoreTitles(): void {
    for (const entry of stashedList) {
      if (entry.el.isConnected && !entry.el.hasAttribute('title')) {
        entry.el.setAttribute('title', entry.title);
      }
      stashedTitles.delete(entry.el);
    }
    stashedList = [];
  }

  function stashTitles(from: HTMLElement): void {
    restoreTitles();
    const stopAt = from.closest('button, a, td, th, [role="option"], [role="row"]') ?? from;
    let cursor: HTMLElement | null = from;
    while (cursor) {
      const value = cursor.getAttribute('title');
      if (value !== null) {
        stashedTitles.set(cursor, value);
        stashedList.push({ el: cursor, title: value });
        cursor.removeAttribute('title');
      }
      if (cursor === stopAt || cursor === document.body) break;
      cursor = cursor.parentElement;
    }
  }

  function clearTimer(): void {
    if (pendingTimer !== undefined) {
      window.clearTimeout(pendingTimer);
      pendingTimer = undefined;
    }
    pendingElement = null;
  }

  async function reposition(): Promise<void> {
    if (!active) return;
    await tick();
    if (!active || !tipEl || !active.element.isConnected) return;
    position = computeTooltipPosition(
      active.element.getBoundingClientRect(),
      tipEl.getBoundingClientRect(),
      { width: window.innerWidth, height: window.innerHeight }
    );
  }

  function showMatch(match: OverflowTooltipMatch): void {
    stashTitles(match.element);
    active = match;
    void reposition();
  }

  function hide(): void {
    clearTimer();
    if (active) active = null;
    restoreTitles();
  }

  function scheduleMatch(target: EventTarget | null, immediate: boolean): void {
    const match = findOverflowTooltip(target, stashedTitles);
    if (!match) {
      if (active && target instanceof Node && active.element.contains(target)) return;
      hide();
      return;
    }

    if (active?.element === match.element) {
      if (active.text !== match.text) {
        active = match;
        void reposition();
      }
      return;
    }

    if (pendingElement === match.element) return;

    clearTimer();
    if (immediate || active) {
      showMatch(match);
      return;
    }

    pendingElement = match.element;
    pendingTimer = window.setTimeout(() => {
      pendingTimer = undefined;
      pendingElement = null;
      if (!match.element.isConnected) return;
      showMatch(match);
    }, HOVER_DELAY_MS);
  }

  onMount(() => {
    const onPointerOver = (event: PointerEvent) => {
      scheduleMatch(event.target, false);
    };

    const onPointerOut = (event: PointerEvent) => {
      const currentEl = active?.element ?? pendingElement;
      if (!currentEl) return;
      const related = event.relatedTarget;
      if (related instanceof Node && currentEl.contains(related)) return;
      if (related) {
        const nextMatch = findOverflowTooltip(related, stashedTitles);
        if (nextMatch) {
          scheduleMatch(related, active !== null);
          return;
        }
      }
      hide();
    };

    const onFocusIn = (event: FocusEvent) => {
      scheduleMatch(event.target, true);
    };

    const onKeyDown = (event: KeyboardEvent) => {
      if (event.key === 'Escape') hide();
    };

    document.addEventListener('pointerover', onPointerOver, true);
    document.addEventListener('pointerout', onPointerOut, true);
    document.addEventListener('pointerdown', hide, true);
    document.addEventListener('focusin', onFocusIn, true);
    document.addEventListener('focusout', hide, true);
    document.addEventListener('scroll', hide, true);
    document.addEventListener('keydown', onKeyDown, true);
    window.addEventListener('blur', hide);
    window.addEventListener('resize', hide);

    return () => {
      document.removeEventListener('pointerover', onPointerOver, true);
      document.removeEventListener('pointerout', onPointerOut, true);
      document.removeEventListener('pointerdown', hide, true);
      document.removeEventListener('focusin', onFocusIn, true);
      document.removeEventListener('focusout', hide, true);
      document.removeEventListener('scroll', hide, true);
      document.removeEventListener('keydown', onKeyDown, true);
      window.removeEventListener('blur', hide);
      window.removeEventListener('resize', hide);
    };
  });

  onDestroy(() => {
    clearTimer();
    restoreTitles();
  });
</script>

{#if active}
  <div
    bind:this={tipEl}
    role="tooltip"
    class="overflow-tooltip"
    class:mono={active.mono}
    data-placement={position.placement}
    style:left="{position.left}px"
    style:top="{position.top}px"
  >
    {active.text}
  </div>
{/if}

<style>
  .overflow-tooltip {
    position: fixed;
    z-index: var(--layer-tooltip);
    pointer-events: none;
    max-width: min(420px, calc(100vw - 24px));
    padding: 6px 10px;
    border-radius: 7px;
    border: 1px solid var(--color-border-strong);
    background: var(--color-surface-raised);
    color: var(--color-text);
    box-shadow: var(--shadow-floating);
    font-size: 12px;
    font-weight: 450;
    line-height: 17px;
    overflow-wrap: anywhere;
  }

  .mono {
    font-family: var(--font-mono);
    font-size: 11.5px;
  }
</style>
