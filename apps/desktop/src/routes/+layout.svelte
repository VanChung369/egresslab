<script lang="ts">
  import type { Snippet } from 'svelte';
  import '../app.css';
  import AppShell from '$lib/layouts/AppShell.svelte';

  let { children }: { children: Snippet } = $props();
</script>

<AppShell>
  {@render children()}
</AppShell>
