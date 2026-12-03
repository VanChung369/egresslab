<script lang="ts">
  let { text }: { text: string } = $props();
</script>

<div class="menu-label text-overline" role="presentation">{text}</div>

<style>
  .menu-label {
    padding: 6px 8px 4px;
  }
</style>
