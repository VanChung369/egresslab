<script lang="ts" module>
  export type PopoverTriggerProps = {
    'aria-haspopup': 'dialog';
    'aria-expanded': boolean;
    onclick: () => void;
  };
</script>

<script lang="ts">
  import { tick, type Snippet } from 'svelte';
  import { focusableIn, pushLayer } from './layers';

  let {
    label,
    align = 'start',
    trigger,
    children
  }: {
    label: string;
    align?: 'start' | 'end';
    trigger: Snippet<[PopoverTriggerProps]>;
    children: Snippet;
  } = $props();

  let open = $state(false);
  let anchor = $state<HTMLSpanElement>();
  let panel = $state<HTMLDivElement>();

  async function show(): Promise<void> {
    open = true;
    await tick();
    if (panel) (focusableIn(panel)[0] ?? panel).focus();
  }

  function close(): void {
    if (!open) return;
    open = false;
    anchor?.querySelector<HTMLElement>('button, [tabindex]')?.focus();
  }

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
</script>

<span class="anchor" bind:this={anchor}>
  {@render trigger({
    'aria-haspopup': 'dialog',
    'aria-expanded': open,
    onclick: () => (open ? close() : void show())
  })}
  {#if open}
    <div
      class="popover"
      class:end={align === 'end'}
      role="dialog"
      aria-label={label}
      tabindex="-1"
      bind:this={panel}
    >
      {@render children()}
    </div>
  {/if}
</span>

<style>
  .anchor {
    position: relative;
    display: inline-flex;
  }

  .popover {
    position: absolute;
    top: calc(100% + 6px);
    left: 0;
    z-index: var(--layer-popover);
    min-width: 240px;
    padding: 12px;
    border-radius: var(--radius-node);
    border: 1px solid var(--color-border-strong);
    background: var(--color-surface-raised);
    box-shadow: var(--shadow-floating);
    animation: fade-in 0.12s ease-out;
  }

  .end {
    left: auto;
    right: 0;
  }
</style>
