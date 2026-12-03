<script lang="ts">
  import Button from '$lib/components/buttons/Button.svelte';
  import Menu from '$lib/components/overlays/Menu.svelte';
  import MenuItem from '$lib/components/overlays/MenuItem.svelte';
  import { locale, locales, setLocale, t } from '$lib/i18n/index.svelte';

  let { align = 'end' }: { align?: 'start' | 'end' } = $props();

  const current = $derived(locales.find((option) => option.code === locale()) ?? locales[0]);
</script>

<Menu label={t('app.language')} {align}>
  {#snippet trigger(props)}
    <Button {...props} variant="ghost" size="sm" icon="globe" title={t('app.language')}>
      <span lang={current.code}>{current.name}</span>
    </Button>
  {/snippet}
  {#each locales as option (option.code)}
    <MenuItem checked={option.code === current.code} onselect={() => setLocale(option.code)}>
      <span lang={option.code}>{option.name}</span>
    </MenuItem>
  {/each}
</Menu>
