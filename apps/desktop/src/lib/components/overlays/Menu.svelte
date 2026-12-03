<script lang="ts" module>
  export type MenuTriggerProps = {
    'aria-haspopup': 'menu';
    'aria-expanded': boolean;
    onclick: () => void;
  };
</script>

<script lang="ts">
  import { setContext, tick, type Snippet } from 'svelte';
  import { pushLayer } from './layers';

  let {
    label,
    align = 'start',
    trigger,
    children
  }: {
    label: string;
    align?: 'start' | 'end';
    trigger: Snippet<[MenuTriggerProps]>;
    children: Snippet;
  } = $props();

  let open = $state(false);
  let anchor = $state<HTMLSpanElement>();
  let panel = $state<HTMLDivElement>();
  let position = $state({ top: 0, left: 0, right: 0 });

  function items(): HTMLButtonElement[] {
    return [
      ...(panel?.querySelectorAll<HTMLButtonElement>('[role^="menuitem"]:not(:disabled)') ?? [])
    ];
  }

  async function show(): Promise<void> {
    if (!anchor) return;
    const rect = anchor.getBoundingClientRect();
    position = { top: rect.bottom + 4, left: rect.left, right: window.innerWidth - rect.right };
    open = true;
    await tick();
    items()[0]?.focus();
  }

  function close(): void {
    if (!open) return;
    open = false;
    anchor?.querySelector<HTMLElement>('button, [tabindex]')?.focus();
  }

  setContext('menu', { close });

  $effect(() => {
    if (!open) return;
    const releaseLayer = pushLayer(close);
    const onPointerDown = (event: PointerEvent) => {
      const target = event.target as Node;
      if (!panel?.contains(target) && !anchor?.contains(target)) close();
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
    style:left={align === 'start' ? `${position.left}px` : undefined}
    style:right={align === 'end' ? `${position.right}px` : undefined}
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
    min-width: 220px;
    padding: 4px;
    border-radius: 9px;
    border: 1px solid var(--color-border-strong);
    background: var(--color-surface-raised);
    box-shadow: var(--shadow-floating);
    animation: fade-in 0.1s ease-out;
  }
</style>
