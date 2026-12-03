<script lang="ts">
  import { onMount, type Snippet } from 'svelte';
  import { toApiError, type ApiError } from '$lib/api/errors';
  import { getHealth, type Health } from '$lib/api/runtime';

  let { children }: { children: Snippet } = $props();

  let health = $state<Health | null>(null);
  let error = $state<ApiError | null>(null);

  onMount(() => {
    getHealth().then(
      (value) => (health = value),
      (reason) => (error = toApiError(reason))
    );
  });
</script>

<div class="shell">
  <header class="topbar">
    <strong>EgressLab</strong>
    <span class="controller">
      {#if health}
        Controller {health.version} · {health.platform} · {health.mode}
      {:else if error}
        <span class="bad">Controller unavailable: {error.code}</span>
      {:else}
        Connecting to the controller…
      {/if}
    </span>
  </header>

  <main>
    {@render children()}
  </main>
</div>

<style>
  .shell {
    min-height: 100vh;
    display: flex;
    flex-direction: column;
  }

  .topbar {
    display: flex;
    align-items: center;
    justify-content: space-between;
    gap: 16px;
    padding: 12px 24px;
    border-bottom: 1px solid var(--border);
    background: var(--surface);
  }

  .controller {
    color: var(--muted);
    font-size: 12px;
  }

  .bad {
    color: var(--crit);
  }

  main {
    flex: 1;
    padding: 24px;
    max-width: 1200px;
    width: 100%;
    margin: 0 auto;
  }
</style>
