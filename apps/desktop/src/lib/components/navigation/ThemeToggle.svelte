<script lang="ts">
  import Button from '$lib/components/buttons/Button.svelte';
  import { t } from '$lib/i18n/index.svelte';
  import { theme, toggleTheme } from '$lib/theme/index.svelte';

  const dark = $derived(theme() === 'dark');
  const label = $derived(dark ? t('theme.switchToLight') : t('theme.switchToDark'));
</script>

<Button
  variant="ghost"
  size="sm"
  icon={dark ? 'sun' : 'moon'}
  {label}
  title={label}
  onclick={toggleTheme}
/>
