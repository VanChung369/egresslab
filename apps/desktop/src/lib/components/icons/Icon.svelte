<script lang="ts">
  import { icons, type IconName } from '.';

  let {
    name,
    size = 16,
    strokeWidth,
    spin = false,
    label,
    class: className = ''
  }: {
    name: IconName;
    size?: number;
    strokeWidth?: number;
    spin?: boolean;
    label?: string;
    class?: string;
  } = $props();

  const strokeBySize: Record<number, number> = { 12: 2.1, 13: 2.1, 14: 1.9, 20: 1.6, 24: 1.5 };
  const stroke = $derived(strokeWidth ?? strokeBySize[size] ?? 1.75);
  const file = $derived(icons[name]);
  const viewBox = $derived(/viewBox="([^"]+)"/.exec(file)?.[1] ?? '0 0 24 24');
  const body = $derived(file.replace(/^[\s\S]*?<svg[^>]*>|<\/svg>\s*$/g, '').trim());
</script>

<svg
  class="icon {className}"
  class:spin
  width={size}
  height={size}
  {viewBox}
  fill="none"
  stroke="currentColor"
  stroke-width={stroke}
  stroke-linecap="round"
  stroke-linejoin="round"
  role={label ? 'img' : undefined}
  aria-label={label}
  aria-hidden={label ? undefined : 'true'}
  focusable="false"
>
  {@html body}
</svg>

<style>
  .icon {
    flex: none;
    display: block;
  }

  .spin {
    animation: spin 1s linear infinite;
  }
</style>
