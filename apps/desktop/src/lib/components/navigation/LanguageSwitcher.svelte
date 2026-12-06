<script lang="ts">
  import Button from '$lib/components/buttons/Button.svelte';
  import Icon from '$lib/components/icons/Icon.svelte';
  import Menu from '$lib/components/overlays/Menu.svelte';
  import MenuItem from '$lib/components/overlays/MenuItem.svelte';
  import { locale, locales, setLocale, t } from '$lib/i18n/index.svelte';

  let {
    align = 'end',
    variant = 'button'
  }: { align?: 'start' | 'end'; variant?: 'button' | 'nav' } = $props();

  const current = $derived(locales.find((option) => option.code === locale()) ?? locales[0]);
</script>

<Menu label={t('app.language')} {align}>
  {#snippet trigger(props)}
    {#if variant === 'nav'}
      <button {...props} type="button" class="nav-lang" title={t('app.language')}>
        <span class="nav-icon"><Icon name="globe" size={16} /></span>
        <span class="nav-label" lang={current.code}>{current.name}</span>
      </button>
    {:else}
      <Button {...props} variant="ghost" size="sm" icon="globe" title={t('app.language')}>
        <span lang={current.code}>{current.name}</span>
      </Button>
    {/if}
  {/snippet}
  {#each locales as option (option.code)}
    <MenuItem checked={option.code === current.code} onselect={() => setLocale(option.code)}>
      <span lang={option.code}>{option.name}</span>
    </MenuItem>
  {/each}
</Menu>

<style>
  .nav-lang {
    display: flex;
    align-items: center;
    gap: 10px;
    width: 100%;
    height: 34px;
    padding: 0 10px;
    border: 0;
    border-radius: var(--radius-control);
    background: transparent;
    color: var(--color-text-secondary);
    font-size: 13px;
    font-weight: 500;
    text-align: left;
    cursor: pointer;
  }

  .nav-lang:hover {
    background: var(--color-hover);
    color: var(--color-text);
  }

  .nav-lang:focus-visible {
    box-shadow: var(--focus-ring);
  }

  .nav-icon {
    display: inline-grid;
    flex: none;
  }

  .nav-label {
    flex: 1 1 auto;
    min-width: 0;
  }
</style>
