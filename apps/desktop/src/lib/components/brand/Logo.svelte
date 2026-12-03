<script lang="ts">
  import logo from '$lib/assets/brand/egresslab-logo.svg?raw';
  import { svgParts } from '$lib/components/icons/svg';

  let { size = 28, label }: { size?: number; label?: string } = $props();

  const parts = svgParts(logo);
</script>

<svg
  class="logo"
  width={size}
  height={size}
  viewBox={parts.viewBox}
  fill="none"
  role={label ? 'img' : undefined}
  aria-label={label}
  aria-hidden={label ? undefined : 'true'}
  focusable="false"
>
  {@html parts.body}
</svg>

<style>
  .logo {
    flex: none;
    display: block;
  }
</style>
