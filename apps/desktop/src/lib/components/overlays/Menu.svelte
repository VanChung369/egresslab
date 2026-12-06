<script lang="ts" module>
  export type MenuTriggerProps = {
    'aria-haspopup': 'menu';
    'aria-expanded': boolean;
    onclick: () => void;
  };
  export type MenuPoint = { x: number; y: number };
</script>

<script lang="ts">
  import { setContext, tick, untrack, type Snippet } from 'svelte';
  import { pushLayer } from './layers';

  let {
    label,
    align = 'start',
    contextPoint,
    trigger,
    children
  }: {
    label: string;
    align?: 'start' | 'end';
    contextPoint?: MenuPoint;
    trigger: Snippet<[MenuTriggerProps]>;
    children: Snippet;
  } = $props();

  let open = $state(false);
  let anchor = $state<HTMLSpanElement>();
  let panel = $state<HTMLDivElement>();
  let position = $state({ top: 0, left: 0 });
  let focusBeforeOpen: HTMLElement | null;

  function items(): HTMLButtonElement[] {
    return [
      ...(panel?.querySelectorAll<HTMLButtonElement>('[role^="menuitem"]:not(:disabled)') ?? [])
    ];
  }

  async function show(point?: MenuPoint): Promise<void> {
    if (!anchor) return;
    const rect = anchor.getBoundingClientRect();
    if (!open) focusBeforeOpen = document.activeElement as HTMLElement | null;
    open = true;
    await tick();
    if (!panel || !open) return;
    const scale = panel.currentCSSZoom || 1;
    const { width, height } = panel.getBoundingClientRect();
    const left = point?.x ?? (align === 'start' ? rect.left : rect.right - width);
    const top =
      point?.y ??
      (rect.bottom + 4 + height > window.innerHeight && rect.top > height
        ? rect.top - height - 4
        : rect.bottom + 4);
    position = {
      top: Math.max(8, Math.min(top, window.innerHeight - height - 8)) / scale,
      left: Math.max(8, Math.min(left, window.innerWidth - width - 8)) / scale
    };
    items()[0]?.focus();
  }

  function close(restore = true): void {
    if (!open) return;
    open = false;
    if (restore)
      (focusBeforeOpen ?? anchor?.querySelector<HTMLElement>('button, [tabindex]'))?.focus();
  }

  setContext('menu', { close });

  $effect(() => {
    if (contextPoint) {
      const point = contextPoint;
      untrack(() => void show(point));
    }
  });

  $effect(() => {
    if (!open) return;
    const releaseLayer = pushLayer(close);
    const onPointerDown = (event: PointerEvent) => {
      const target = event.target as Node;
      if (!panel?.contains(target) && !anchor?.contains(target)) close(false);
    };
    window.addEventListener('pointerdown', onPointerDown);
    return () => {
      releaseLayer();
      window.removeEventListener('pointerdown', onPointerDown);
    };
  });

  function onkeydown(event: KeyboardEvent): void {
    const list = items();
    if (list.length === 0) return;
    const index = list.indexOf(document.activeElement as HTMLButtonElement);
    let next: number;
    if (event.key === 'ArrowDown') next = (index + 1) % list.length;
    else if (event.key === 'ArrowUp') next = (index - 1 + list.length) % list.length;
    else if (event.key === 'Home') next = 0;
    else if (event.key === 'End') next = list.length - 1;
    else if (event.key === 'Tab') {
      close();
      return;
    } else return;
    event.preventDefault();
    list[next].focus();
  }
</script>

<span class="anchor" bind:this={anchor}>
  {@render trigger({
    'aria-haspopup': 'menu',
    'aria-expanded': open,
    onclick: () => (open ? close() : void show())
  })}
</span>

{#if open}
  <div
    class="menu"
    role="menu"
    aria-label={label}
    tabindex="-1"
    style:top="{position.top}px"
    style:left="{position.left}px"
    bind:this={panel}
    {onkeydown}
  >
    {@render children()}
  </div>
{/if}

<style>
  .anchor {
    display: inline-flex;
  }

  .menu {
    position: fixed;
    z-index: var(--layer-menu);
    display: flex;
    flex-direction: column;
    min-width: min(220px, calc((100vw - 16px) / var(--scale, 1)));
    max-width: calc((100vw - 16px) / var(--scale, 1));
    max-height: calc((100vh - 16px) / var(--scale, 1));
    overflow: auto;
    padding: 4px;
    border-radius: 9px;
    border: 1px solid var(--color-border-strong);
    background: var(--color-surface-raised);
    box-shadow: var(--shadow-floating);
    animation: fade-in 0.1s ease-out;
  }
</style>
