<script lang="ts">
  let { code, name }: { code: string; name?: string } = $props();
</script>

<abbr class="flag" title={name}>{code.toUpperCase()}</abbr>

<style>
  .flag {
    display: inline-grid;
    place-items: center;
    height: 18px;
    min-width: 26px;
    padding: 0 4px;
    border-radius: 4px;
    border: 1px solid var(--color-border-strong);
    color: var(--color-text-secondary);
    font-family: var(--font-mono);
    font-size: 10.5px;
    font-weight: 600;
    letter-spacing: 0.03em;
    text-decoration: none;
  }
</style>
