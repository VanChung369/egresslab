<script lang="ts">
  let { width = '100%', height = '14px' }: { width?: string; height?: string } = $props();
</script>

<span class="skeleton" style:width style:height aria-hidden="true"></span>

<style>
  .skeleton {
    display: block;
    border-radius: 6px;
    background: linear-gradient(
      90deg,
      var(--color-surface-raised) 0%,
      var(--color-pressed) 50%,
      var(--color-surface-raised) 100%
    );
    background-size: 200% 100%;
    animation: shimmer 1.3s ease-in-out infinite;
  }
</style>
