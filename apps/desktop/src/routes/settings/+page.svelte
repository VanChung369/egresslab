<script lang="ts">
  import { goto } from '$app/navigation';
  import Button from '$lib/components/buttons/Button.svelte';
  import Card from '$lib/components/data/Card.svelte';
  import KeyValueList from '$lib/components/data/KeyValueList.svelte';
  import NavItem from '$lib/components/navigation/NavItem.svelte';
  import SegmentedControl from '$lib/components/inputs/SegmentedControl.svelte';
  import Select from '$lib/components/inputs/Select.svelte';
  import Switch from '$lib/components/inputs/Switch.svelte';
  import SettingRow from '$lib/components/patterns/SettingRow.svelte';
  import Kbd from '$lib/components/status/Kbd.svelte';
  import PageHeader from '$lib/features/PageHeader.svelte';
  import { controllerHealth } from '$lib/health/index.svelte';
  import { locale, locales, setLocale, t } from '$lib/i18n/index.svelte';
  import {
    densities,
    preferences,
    setDensity,
    setMotion,
    setUiScale,
    uiScales
  } from '$lib/state/preferences.svelte';
  import { commandShortcutKey } from '$lib/state/platform';
  import { runtimeState } from '$lib/state/runtime.svelte';
  import { setTheme, theme, themes } from '$lib/theme/index.svelte';

  const sections = ['appearance', 'runtime', 'routing', 'keys', 'diagnostics'] as const;
  let section = $state<(typeof sections)[number]>('appearance');

  const icons = {
    appearance: 'sun',
    runtime: 'server',
    routing: 'shield-check',
    keys: 'keyboard',
    diagnostics: 'bug'
  } as const;

  const controller = controllerHealth();
  const runtime = runtimeState();
  const prefs = preferences();

  const selectedTheme = $derived(theme());
  const themeOptions = $derived(
    themes.map((value) => ({ value, label: t(`settings.theme.${value}`) }))
  );
  const densityOptions = $derived(
    densities.map((value) => ({ value, label: t(`settings.density.${value}`) }))
  );
  const scaleOptions = $derived(uiScales.map((value) => ({ value, label: `${value}%` })));

  const shortcuts = $derived([
    { key: t(commandShortcutKey()), desc: t('settings.keys.cmd') },
    { key: 'Esc', desc: t('settings.keys.esc') },
    { key: 'Alt 1 … 8', desc: t('settings.keys.nav') },
    { key: 'Alt N', desc: t('settings.keys.newEndpoint') },
    { key: 'Alt T', desc: t('settings.keys.theme') },
    { key: '↑ ↓ Enter', desc: t('settings.keys.paletteNav') }
  ]);
</script>

<PageHeader title={t('settings.title')} description={t('settings.description')} />

<div class="settings">
  <nav class="set-nav" aria-label={t('settings.title')}>
    <ul class="set-list">
      {#each sections as item (item)}
        <NavItem
          icon={icons[item]}
          label={t(`settings.section.${item}`)}
          active={item === section}
          onclick={() => (section = item)}
        />
      {/each}
    </ul>
  </nav>

  <Card title={t(`settings.section.${section}`)}>
    {#if section === 'appearance'}
      <div class="rows">
        <SettingRow title={t('settings.theme')} description={t('settings.themeHint')}>
          {#snippet control()}
            <SegmentedControl
              label={t('settings.theme')}
              value={selectedTheme}
              options={themeOptions}
              onchange={setTheme}
            />
          {/snippet}
        </SettingRow>
        <SettingRow title={t('settings.density')} description={t('settings.densityHint')}>
          {#snippet control()}
            <SegmentedControl
              label={t('settings.density')}
              value={prefs.density}
              options={densityOptions}
              onchange={setDensity}
            />
          {/snippet}
        </SettingRow>
        <SettingRow title={t('settings.uiScale')} description={t('settings.uiScaleHint')}>
          {#snippet control()}
            <SegmentedControl
              label={t('settings.uiScale')}
              value={prefs.uiScale}
              options={scaleOptions}
              onchange={setUiScale}
            />
          {/snippet}
        </SettingRow>
        <SettingRow title={t('settings.motion')} description={t('settings.motionHint')}>
          {#snippet control()}
            <Switch checked={prefs.motion} label={t('settings.motion')} onchange={setMotion} />
          {/snippet}
        </SettingRow>
        <SettingRow title={t('app.language')}>
          {#snippet control()}
            <Select
              id="settings-language"
              value={locale()}
              options={locales.map((option) => ({ value: option.code, label: option.name }))}
              onchange={setLocale}
            />
          {/snippet}
        </SettingRow>
      </div>
    {:else if section === 'runtime'}
      <div class="col-stack">
        <p class="text-secondary">{t('runtimes.description')}</p>
        <KeyValueList
          items={[
            {
              label: t('app.controllerLabel'),
              value: controller.health
                ? t('app.controller', {
                    version: controller.health.version,
                    platform: controller.health.platform,
                    mode: controller.health.mode
                  })
                : controller.error
                  ? controller.error.code
                  : t('app.connecting'),
              mono: Boolean(controller.health)
            },
            {
              label: t('runtimes.trusted.title'),
              value: t('app.trustedRuntimes', { count: runtime.config?.runtimes.length ?? 0 })
            }
          ]}
        />
        <div>
          <Button icon="server" onclick={() => void goto('/runtimes')}>
            {t('runtimes.title')}
          </Button>
        </div>
      </div>
    {:else if section === 'routing'}
      <div class="rows">
        <SettingRow
          title={t('profiles.killSwitch')}
          description={t('endpoints.wizard.killSwitchHint')}
          lockLabel={t('common.alwaysOn')}
        >
          {#snippet control()}
            <Switch checked locked label={t('profiles.killSwitch')} />
          {/snippet}
        </SettingRow>
        <SettingRow
          title={t('profiles.uniqueIp')}
          description={t('profiles.requirement.egress')}
          lockLabel={t('common.enforced')}
        />
        <SettingRow
          title={t('profiles.dnsPolicy')}
          description={t('profiles.dnsThroughRoute')}
          lockLabel={t('common.enforced')}
        />
        <SettingRow
          title={t('profiles.ipv6Policy')}
          description={t('profiles.ipv4ProxyOnly')}
          lockLabel={t('common.enforced')}
        />
        <SettingRow
          title={t('endpoints.authentication')}
          description={t('endpoints.managedCredentials')}
          lockLabel={t('endpoints.wizard.keychain')}
        />
      </div>
      <div class="foot-btn">
        <Button icon="route" onclick={() => void goto('/profiles')}>
          {t('profiles.title')}
        </Button>
      </div>
    {:else if section === 'keys'}
      <div class="rows">
        {#each shortcuts as item (item.key)}
          <div class="key-row">
            <span>{item.desc}</span>
            <Kbd>{item.key}</Kbd>
          </div>
        {/each}
      </div>
    {:else}
      <div class="col-stack">
        <p class="text-secondary">{t('activity.description')}</p>
        <div class="btn-row">
          <Button icon="file" onclick={() => void goto('/activity')}>{t('activity.title')}</Button>
          <Button icon="list" onclick={() => void goto('/operations')}
            >{t('operations.title')}</Button
          >
        </div>
      </div>
    {/if}
  </Card>
</div>

<style>
  .settings {
    display: flex;
    gap: 24px;
    align-items: flex-start;
    flex-wrap: wrap;
  }

  .set-nav {
    width: 230px;
    flex: none;
  }

  .set-list {
    display: flex;
    flex-direction: column;
    gap: 1px;
    margin: 0;
    padding: 0;
    list-style: none;
  }

  .settings > :global(.card) {
    flex: 999 1 560px;
    min-width: 0;
  }

  .rows {
    display: flex;
    flex-direction: column;
  }

  .col-stack {
    display: flex;
    flex-direction: column;
    gap: 16px;
  }

  .foot-btn {
    padding-top: 14px;
  }

  .btn-row {
    display: flex;
    gap: 8px;
    flex-wrap: wrap;
  }

  .key-row {
    display: flex;
    align-items: center;
    justify-content: space-between;
    gap: 16px;
    padding: 12px 0;
    border-bottom: 1px solid var(--color-border);
  }

  .key-row:last-child {
    border-bottom: 0;
  }

  @media (max-width: 760px) {
    .set-nav {
      width: 100%;
    }
  }
</style>
