<script lang="ts">
  import type { ApiError } from '$lib/api/errors';

  let { error, title = 'Request failed' }: { error: ApiError; title?: string } = $props();
</script>

<div class="banner" role="alert">
  <strong>{title}</strong>
  <code>{error.code}</code>
  <span>{error.message}</span>
</div>

<style>
  .banner {
    display: flex;
    flex-wrap: wrap;
    gap: 8px;
    align-items: baseline;
    padding: 10px 14px;
    border: 1px solid var(--crit-border);
    background: var(--crit-bg);
    border-radius: 8px;
    margin-bottom: 16px;
  }

  code {
    color: var(--crit);
  }
</style>
