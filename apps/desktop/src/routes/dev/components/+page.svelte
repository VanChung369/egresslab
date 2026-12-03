<script lang="ts">
  import Button from '$lib/components/buttons/Button.svelte';
  import TextButton from '$lib/components/buttons/TextButton.svelte';
  import ChartLegend from '$lib/components/charts/ChartLegend.svelte';
  import ShareBar from '$lib/components/charts/ShareBar.svelte';
  import Sparkline from '$lib/components/charts/Sparkline.svelte';
  import BulkActionBar from '$lib/components/data/BulkActionBar.svelte';
  import Card from '$lib/components/data/Card.svelte';
  import CellTitle from '$lib/components/data/CellTitle.svelte';
  import CodeBlock from '$lib/components/data/CodeBlock.svelte';
  import KeyValueList from '$lib/components/data/KeyValueList.svelte';
  import MetricTile from '$lib/components/data/MetricTile.svelte';
  import MetricTiles from '$lib/components/data/MetricTiles.svelte';
  import SortButton from '$lib/components/data/SortButton.svelte';
  import Table from '$lib/components/data/Table.svelte';
  import Tabs from '$lib/components/data/Tabs.svelte';
  import Banner from '$lib/components/feedback/Banner.svelte';
  import EmptyState from '$lib/components/feedback/EmptyState.svelte';
  import ProgressBar from '$lib/components/feedback/ProgressBar.svelte';
  import Skeleton from '$lib/components/feedback/Skeleton.svelte';
  import { showToast } from '$lib/components/feedback/toasts.svelte';
  import Checkbox from '$lib/components/inputs/Checkbox.svelte';
  import Chip from '$lib/components/inputs/Chip.svelte';
  import Field from '$lib/components/inputs/Field.svelte';
  import Fieldset from '$lib/components/inputs/Fieldset.svelte';
  import OptionCard from '$lib/components/inputs/OptionCard.svelte';
  import SearchInput from '$lib/components/inputs/SearchInput.svelte';
  import SegmentedControl from '$lib/components/inputs/SegmentedControl.svelte';
  import Select from '$lib/components/inputs/Select.svelte';
  import Switch from '$lib/components/inputs/Switch.svelte';
  import TextInput from '$lib/components/inputs/TextInput.svelte';
  import Textarea from '$lib/components/inputs/Textarea.svelte';
  import Breadcrumbs from '$lib/components/navigation/Breadcrumbs.svelte';
  import LanguageSwitcher from '$lib/components/navigation/LanguageSwitcher.svelte';
  import ThemeToggle from '$lib/components/navigation/ThemeToggle.svelte';
  import HealthButton from '$lib/components/navigation/HealthButton.svelte';
  import NavGroup from '$lib/components/navigation/NavGroup.svelte';
  import NavItem from '$lib/components/navigation/NavItem.svelte';
  import Drawer from '$lib/components/overlays/Drawer.svelte';
  import Menu from '$lib/components/overlays/Menu.svelte';
  import MenuItem from '$lib/components/overlays/MenuItem.svelte';
  import MenuLabel from '$lib/components/overlays/MenuLabel.svelte';
  import MenuSeparator from '$lib/components/overlays/MenuSeparator.svelte';
  import Modal from '$lib/components/overlays/Modal.svelte';
  import Popover from '$lib/components/overlays/Popover.svelte';
  import Tooltip from '$lib/components/overlays/Tooltip.svelte';
  import Guarantees from '$lib/components/patterns/Guarantees.svelte';
  import Lifecycle from '$lib/components/patterns/Lifecycle.svelte';
  import RoutePath from '$lib/components/patterns/RoutePath.svelte';
  import StageStrip from '$lib/components/patterns/StageStrip.svelte';
  import StatusStrip from '$lib/components/patterns/StatusStrip.svelte';
  import Badge from '$lib/components/status/Badge.svelte';
  import CopyButton from '$lib/components/status/CopyButton.svelte';
  import CountryFlag from '$lib/components/status/CountryFlag.svelte';
  import Kbd from '$lib/components/status/Kbd.svelte';
  import StatusDot from '$lib/components/status/StatusDot.svelte';
  import Tag from '$lib/components/status/Tag.svelte';
  import Logo from '$lib/components/brand/Logo.svelte';
  import Icon from '$lib/components/icons/Icon.svelte';
  import { icons, type IconName } from '$lib/components/icons';
  import Text from '$lib/components/typography/Text.svelte';
  import { onMount } from 'svelte';
  import { locale } from '$lib/i18n/index.svelte';
  import { theme } from '$lib/theme/index.svelte';
  import { sample } from './samples';
  import { colorGroups, contrast, readColorTokens, tokenValue, type ColorToken } from './tokens';

  const iconNames = Object.keys(icons) as IconName[];
  const traffic = Array.from({ length: 30 }, (_, i) => 3.4 * (1 + 0.22 * Math.sin(i / 3.5)));

  let name = $state('');
  let port = $state('1080');
  let config = $state<string>(sample.inputs.configValue);
  let search = $state('');
  let location = $state<string>('all');
  let enforced = $state(true);
  let redact = $state(true);
  let range = $state<string>('1h');
  let chip = $state<'errors' | 'warnings'>('errors');
  let protocol = $state<'socks' | 'http'>('socks');
  let tab = $state<string>('proxy');
  const selected = 'px-03';
  let modalOpen = $state(false);
  let drawerOpen = $state(false);

  let colorTokens = $state<ColorToken[]>([]);
  let contrasts = $state<Record<string, string>>({});
  let tokenValues = $state<Record<string, string>>({});
  const layoutItems = $derived(
    sample.spacing.layouts.map((layout) => ({
      label: layout.use,
      value: `${layout.token} · ${tokenValues[layout.token] ?? ''}`,
      mono: true
    }))
  );

  onMount(() => {
    colorTokens = readColorTokens();
    const tokens = [...sample.spacing.steps, ...sample.spacing.radii, ...sample.spacing.layouts];
    tokenValues = Object.fromEntries(tokens.map(({ token }) => [token, tokenValue(token)]));
  });

  $effect(() => {
    theme();
    contrasts = Object.fromEntries(
      colorTokens.flatMap((token) => {
        if (!token.contrastWith) return [];
        const ratio = contrast(tokenValue(token.name), tokenValue(token.contrastWith));
        return ratio ? [[token.name, ratio]] : [];
      })
    );
  });

  let typeElements = $state<HTMLElement[]>([]);
  let typeSpecs = $state<string[]>([]);
  let fontNow = $state('');

  function describe(element: HTMLElement): string {
    const style = getComputedStyle(element);
    const size = parseFloat(style.fontSize);
    const parts = [`${size} / ${parseFloat(style.lineHeight)}`, style.fontWeight];
    const tracking = parseFloat(style.letterSpacing);
    if (tracking)
      parts.push(`${tracking > 0 ? '+' : ''}${Math.round((tracking / size) * 1000) / 10}%`);
    if (style.fontVariantNumeric.includes('tabular-nums')) parts.push('tabular');
    return parts.join(' · ');
  }

  $effect(() => {
    locale();
    typeSpecs = typeElements.map((element) => (element ? describe(element) : ''));
    const first = typeElements[0];
    fontNow = first ? getComputedStyle(first).fontFamily.split(',')[0].replace(/['"]/g, '') : '';
  });
</script>

<header class="intro">
  <h1>{sample.title}</h1>
  <p class="text-secondary">{sample.description}</p>
</header>

<Card title={sample.sections.color}>
  <div class="stack">
    <p class="text-secondary">{sample.color.description}</p>
    {#each colorGroups as group (group)}
      <div class="stack tight">
        <Text variant="overline">{sample.color.groups[group]}</Text>
        <div class="swatches">
          {#each colorTokens.filter((token) => token.group === group) as token (token.name)}
            <div class="swatch">
              <span class="swatch-color" style:background={`var(${token.name})`}></span>
              <div class="swatch-text">
                <Text variant="code-small" tone="accent" truncate>{token.name}</Text>
                <Text variant="caption">{token.dark} / {token.light}</Text>
                {#if contrasts[token.name]}
                  <Text variant="caption">{sample.color.contrast} {contrasts[token.name]}</Text>
                {/if}
              </div>
            </div>
          {/each}
        </div>
      </div>
    {/each}
  </div>
</Card>

<Card title={sample.sections.typography}>
  <div class="stack">
    <p class="text-secondary">
      {sample.typography.fonts}
      <Text variant="code-small" tone="accent">{fontNow}</Text>
    </p>

    <div class="stack tight">
      <Text variant="overline">{sample.typography.scale}</Text>
      <div class="type-scale">
        {#each sample.typography.roles as role, index (role.variant)}
          <div class="type-row">
            <Text variant="code-small" tone="muted">{role.variant}</Text>
            <Text variant={role.variant} as="div" truncate bind:element={typeElements[index]}>
              {role.sample}
            </Text>
            <Text variant="code-small" tone="muted">{typeSpecs[index] ?? ''}</Text>
          </div>
        {/each}
      </div>
    </div>

    <div class="grid-2">
      <div class="stack tight">
        <Text variant="overline">{sample.typography.tones}</Text>
        <div class="row">
          {#each sample.typography.toneSamples as item (item.tone)}
            <Text tone={item.tone}>{item.sample}</Text>
          {/each}
        </div>
      </div>
      <div class="stack tight">
        <Text variant="overline">{sample.typography.truncate}</Text>
        <Text as="div" truncate>{sample.typography.truncateSample}</Text>
      </div>
      <div class="stack tight">
        <Text variant="overline">{sample.typography.vietnamese}</Text>
        <Text variant="body" lang="vi">{sample.typography.vietnameseSample}</Text>
      </div>
    </div>
  </div>
</Card>

<Card title={sample.sections.spacing}>
  <div class="foundation-grid">
    <div class="stack tight">
      <Text variant="overline">{sample.spacing.scale}</Text>
      {#each sample.spacing.steps as step (step.token)}
        <div class="space-row">
          <Text variant="code-small" tone="accent">{step.token}</Text>
          <span class="space-bar" style:width={`calc(var(${step.token}) * 6)`}></span>
          <Text variant="caption">{tokenValues[step.token]} · {step.use}</Text>
        </div>
      {/each}
    </div>

    <div class="stack tight">
      <Text variant="overline">{sample.spacing.radius}</Text>
      <div class="radii">
        {#each sample.spacing.radii as radius (radius.token)}
          <div class="radius-cell">
            <span class="radius-box" style:border-radius={`var(${radius.token})`}></span>
            <Text variant="code-small" tone="accent">{radius.token}</Text>
            <Text variant="caption">{tokenValues[radius.token]} · {radius.use}</Text>
          </div>
        {/each}
      </div>
    </div>

    <div class="stack tight">
      <Text variant="overline">{sample.spacing.layout}</Text>
      <KeyValueList items={layoutItems} />
    </div>

    <div class="stack tight">
      <Text variant="overline">{sample.spacing.elevation}</Text>
      <Text variant="caption">{sample.spacing.elevationNote}</Text>
      <div class="row">
        <div class="elevation flat"><Text variant="label">{sample.spacing.flat}</Text></div>
        <div class="elevation floating"><Text variant="label">{sample.spacing.floating}</Text></div>
      </div>
    </div>
  </div>
</Card>

<Card title={sample.sections.icons} count={iconNames.length}>
  <div class="row brand-row">
    <Logo size={64} />
    <Logo size={32} />
    <Logo size={16} />
    <Text variant="caption">{sample.brand}</Text>
  </div>
  <div class="icons">
    {#each iconNames as icon (icon)}
      <div class="icon-cell">
        <Icon name={icon} size={20} />
        <span class="text-code-small">{icon}</span>
      </div>
    {/each}
  </div>
</Card>

<div class="columns">
  <Card title={sample.sections.buttons}>
    <div class="stack">
      <div class="row">
        <Button variant="primary" icon="plus">{sample.buttons.create}</Button>
        <Button icon="refresh">{sample.buttons.verify}</Button>
        <Button variant="ghost">{sample.buttons.ghost}</Button>
        <Button variant="danger" icon="trash">{sample.buttons.delete}</Button>
        <Button variant="primary" disabled>{sample.buttons.disabled}</Button>
      </div>
      <div class="row">
        <Button variant="primary" size="lg">{sample.buttons.large}</Button>
        <Button>{sample.buttons.medium}</Button>
        <Button size="sm">{sample.buttons.small}</Button>
        <Button size="xs">{sample.buttons.tiny}</Button>
        <Button icon="more-horizontal" label={sample.buttons.more} />
        <Button variant="ghost" size="sm" icon="copy" label={sample.overlays.tooltip} />
        <Button busy>{sample.buttons.busy}</Button>
        <TextButton chevron>{sample.buttons.link}</TextButton>
      </div>
    </div>
  </Card>

  <Card title={sample.sections.inputs}>
    <div class="stack">
      <div class="grid-2">
        <Field label={sample.inputs.name} for="g-name">
          <TextInput id="g-name" placeholder={sample.inputs.namePlaceholder} bind:value={name} />
        </Field>
        <Field label={sample.inputs.port} for="g-port" error={sample.inputs.portError}>
          <TextInput id="g-port" mono invalid aria-describedby="g-port-message" bind:value={port} />
        </Field>
        <SearchInput
          aria-label={sample.inputs.search}
          placeholder={sample.inputs.search}
          bind:value={search}
        />
        <Select
          aria-label={sample.inputs.location}
          options={sample.inputs.locations}
          bind:value={location}
        />
      </div>
      <Field label={sample.inputs.config} for="g-config" hint={sample.inputs.portHint}>
        <Textarea id="g-config" rows={3} bind:value={config} />
      </Field>
      <div class="row">
        <Switch label={sample.inputs.enforced} bind:checked={enforced} />
        <Switch label={sample.inputs.killSwitch} checked locked />
        <Checkbox bind:checked={redact}>{sample.inputs.redact}</Checkbox>
      </div>
      <div class="row">
        <SegmentedControl
          label={sample.inputs.range}
          options={sample.inputs.ranges}
          bind:value={range}
        />
        <Chip selected={chip === 'errors'} count={6} onclick={() => (chip = 'errors')}>
          {sample.inputs.errors}
        </Chip>
        <Chip selected={chip === 'warnings'} count={9} onclick={() => (chip = 'warnings')}>
          {sample.inputs.warnings}
        </Chip>
      </div>
      <Fieldset legend={sample.inputs.protocol}>
        <div class="grid-2">
          <OptionCard
            name="g-protocol"
            value="socks"
            title={sample.inputs.socks.title}
            description={sample.inputs.socks.description}
            bind:group={protocol}
          />
          <OptionCard
            name="g-protocol"
            value="http"
            title={sample.inputs.http.title}
            description={sample.inputs.http.description}
            bind:group={protocol}
          />
        </div>
      </Fieldset>
    </div>
  </Card>
</div>

<div class="columns">
  <Card title={sample.sections.status}>
    <div class="stack">
      <div class="row">
        <Badge tone="success">{sample.status.active}</Badge>
        <Badge tone="accent" busy>{sample.status.connecting}</Badge>
        <Badge tone="warning">{sample.status.degraded}</Badge>
        <Badge tone="warning" icon="shield-alert">{sample.status.unverified}</Badge>
        <Badge tone="critical" icon="ban">{sample.status.blocked}</Badge>
        <Badge tone="info">{sample.status.info}</Badge>
        <Badge tone="neutral" icon="stop-circle">{sample.status.stopped}</Badge>
      </div>
      <div class="row">
        <Tag>{sample.status.tagSocks}</Tag>
        <Tag>{sample.status.tagHttp}</Tag>
        <CountryFlag code="jp" name={sample.status.flagJapan} />
        <CountryFlag code="us" name={sample.status.flagUs} />
        <Kbd>{sample.status.kbd}</Kbd>
        <span class="row tight">
          <StatusDot tone="success" pulse />
          <span class="text-caption">{sample.status.live}</span>
        </span>
        <span class="row tight">
          <span class="text-code">{sample.status.copyValue}</span>
          <CopyButton value={sample.status.copyValue} />
        </span>
      </div>
    </div>
  </Card>

  <Card title={sample.sections.feedback}>
    {#snippet actions()}
      <Button
        size="sm"
        onclick={() =>
          showToast({
            tone: 'success',
            title: sample.feedback.toastOkTitle,
            body: sample.feedback.toastOkBody
          })}
      >
        {sample.feedback.showSuccess}
      </Button>
      <Button
        size="sm"
        onclick={() =>
          showToast({
            tone: 'critical',
            title: sample.feedback.toastCritTitle,
            body: sample.feedback.toastCritBody
          })}
      >
        {sample.feedback.showError}
      </Button>
    {/snippet}
    <div class="stack">
      <Banner tone="critical" icon="ban" title={sample.feedback.collisionTitle}>
        {sample.feedback.collisionBody}
        {#snippet actions()}
          <Button size="sm" variant="primary">{sample.feedback.rotate}</Button>
          <Button size="sm">{sample.feedback.rebind}</Button>
        {/snippet}
      </Banner>
      <Banner tone="warning" title={sample.feedback.dnsTitle}>{sample.feedback.dnsBody}</Banner>
      <Banner tone="info" title={sample.feedback.sharedTitle}>{sample.feedback.sharedBody}</Banner>
      <Banner tone="success" icon="shield-check" title={sample.feedback.verifiedTitle}>
        {sample.feedback.verifiedBody}
      </Banner>
      <ProgressBar label={sample.feedback.progress} value={62} />
      <ProgressBar label={sample.feedback.progress} />
      <Skeleton width="60%" />
      <EmptyState
        icon="plug"
        title={sample.feedback.emptyTitle}
        description={sample.feedback.emptyBody}
      >
        {#snippet actions()}
          <Button size="sm" icon="plus">{sample.feedback.emptyAction}</Button>
        {/snippet}
      </EmptyState>
    </div>
  </Card>
</div>

<Card title={sample.sections.data} flush>
  <div class="padded stack">
    <MetricTiles>
      {#each sample.data.tiles as tile (tile.label)}
        <MetricTile label={tile.label} value={tile.value} unit={tile.unit}>
          <StatusStrip
            label={sample.patterns.strip}
            segments={[
              { tone: 'success', name: 'px-01' },
              { tone: 'neutral', name: 'px-02' },
              { tone: 'success', name: 'px-03' },
              { tone: 'critical', name: 'px-07' }
            ]}
          />
        </MetricTile>
      {/each}
      <MetricTile
        label={sample.patterns.lifecycleLabel}
        value="4"
        unit="/ 5"
        onclick={() => (drawerOpen = true)}
      >
        {#snippet context()}
          <StageStrip
            label={sample.patterns.stages}
            stages={['done', 'done', 'done', 'current', 'pending']}
          />
        {/snippet}
      </MetricTile>
    </MetricTiles>
    <Tabs label={sample.data.tabsLabel} tabs={sample.data.tabs} bind:value={tab} />
    <KeyValueList items={sample.data.keyValues} />
  </div>
  <BulkActionBar summary={sample.data.selected}>
    <Button size="xs" icon="play">{sample.data.start}</Button>
    <Button size="xs" icon="stop">{sample.data.stop}</Button>
  </BulkActionBar>
  <Table label={sample.data.cardTitle} interactive>
    <thead>
      <tr>
        <th aria-sort="ascending">
          <SortButton active onclick={() => undefined}>{sample.data.columns.endpoint}</SortButton>
        </th>
        <th>{sample.data.columns.listen}</th>
        <th>{sample.data.columns.exit}</th>
        <th>{sample.data.columns.status}</th>
        <th class="numeric">{sample.data.columns.traffic}</th>
      </tr>
    </thead>
    <tbody>
      {#each sample.data.rows as row (row.id)}
        <tr class:selected={selected === row.id}>
          <td><CellTitle title={row.name} subtitle={row.protocol} /></td>
          <td class="text-code">{row.listen}</td>
          <td class="text-code" class:text-critical={!row.ok}>{row.exit}</td>
          <td>
            {#if row.ok}
              <Badge tone="success">{sample.status.active}</Badge>
            {:else}
              <Badge tone="critical" icon="ban">{sample.status.blocked}</Badge>
            {/if}
          </td>
          <td class="numeric">{row.traffic}</td>
        </tr>
      {/each}
    </tbody>
  </Table>
  <div class="padded">
    <CodeBlock>{sample.data.code}</CodeBlock>
  </div>
</Card>

<div class="columns">
  <Card title={sample.sections.overlays}>
    <div class="row">
      <Menu label={sample.overlays.menu}>
        {#snippet trigger(props)}
          <Button {...props} icon="more-horizontal" label={sample.overlays.menu} />
        {/snippet}
        <MenuLabel text={sample.overlays.menu} />
        <MenuItem icon="eye" onselect={() => (drawerOpen = true)}>{sample.overlays.open}</MenuItem>
        <MenuItem icon="copy">{sample.overlays.copy}</MenuItem>
        <MenuItem icon="refresh">{sample.overlays.verify}</MenuItem>
        <MenuItem icon="plus" shortcut={sample.overlays.newShortcut}
          >{sample.overlays.newProxy}</MenuItem
        >
        <MenuItem icon="play" disabled>{sample.overlays.offline}</MenuItem>
        <MenuSeparator />
        <MenuItem icon="trash" danger onselect={() => (modalOpen = true)}
          >{sample.overlays.remove}</MenuItem
        >
      </Menu>
      <Tooltip text={sample.overlays.tooltip}>
        <Button icon="copy" label={sample.overlays.tooltip} />
      </Tooltip>
      <Button onclick={() => (modalOpen = true)}>{sample.overlays.openModal}</Button>
      <Button onclick={() => (drawerOpen = true)}>{sample.overlays.openDrawer}</Button>
      <Popover label={sample.overlays.popover}>
        {#snippet trigger(props)}
          <Button {...props} icon="sliders">{sample.overlays.popover}</Button>
        {/snippet}
        <p class="text-secondary">{sample.overlays.popoverBody}</p>
      </Popover>
    </div>
  </Card>

  <Card title={sample.sections.navigation}>
    <div class="stack">
      <div class="nav-demo">
        <NavGroup label={sample.navigation.group}>
          <NavItem
            icon="layout-dashboard"
            label={sample.navigation.overview}
            count={2}
            countTone="warning"
          />
          <NavItem icon="plug" label={sample.navigation.proxies} count={8} active />
          <NavItem
            icon="shield-check"
            label={sample.navigation.tunnels}
            count={1}
            countTone="critical"
          />
        </NavGroup>
      </div>
      <Breadcrumbs items={sample.navigation.crumbs} />
      <div class="row">
        <HealthButton tone="critical" label={sample.navigation.degraded} />
        <HealthButton tone="success" label={sample.navigation.healthy} />
        <LanguageSwitcher align="start" />
        <ThemeToggle />
      </div>
    </div>
  </Card>
</div>

<Card title={sample.sections.patterns}>
  <div class="stack">
    <Lifecycle label={sample.patterns.lifecycleLabel} steps={sample.patterns.lifecycle} />
    <Guarantees items={sample.patterns.guarantees} />
    <div class="columns">
      <RoutePath label={sample.patterns.pathLabel} hops={sample.patterns.path} />
      <div class="stack">
        <ChartLegend items={sample.patterns.legend} />
        <Sparkline label={sample.patterns.sparkline} values={traffic} series="download" />
        <ShareBar
          label={sample.patterns.share}
          segments={[
            { value: 58, series: 'download' },
            { value: 27, series: 'upload' },
            { value: 15, series: 'accent' }
          ]}
        />
      </div>
    </div>
  </div>
</Card>

<Modal
  bind:open={modalOpen}
  tone="critical"
  icon="trash"
  title={sample.overlays.modalTitle}
  description={sample.overlays.modalBody}
>
  {#snippet footer()}
    <Button onclick={() => (modalOpen = false)}>{sample.overlays.cancel}</Button>
    <Button variant="danger" onclick={() => (modalOpen = false)}>{sample.overlays.confirm}</Button>
  {/snippet}
</Modal>

<Drawer
  bind:open={drawerOpen}
  title={sample.overlays.drawerTitle}
  subtitle={sample.overlays.drawerSubtitle}
>
  {#snippet header()}
    <Tabs label={sample.data.tabsLabel} tabs={sample.data.tabs} bind:value={tab} />
  {/snippet}
  <KeyValueList items={sample.data.keyValues} />
  {#snippet footer()}
    <Button icon="stop">{sample.data.stop}</Button>
    <Button icon="refresh">{sample.overlays.verify}</Button>
  {/snippet}
</Drawer>

<style>
  .intro {
    display: flex;
    flex-direction: column;
    gap: var(--space-xs);
  }

  .columns {
    display: grid;
    grid-template-columns: repeat(auto-fit, minmax(min(520px, 100%), 1fr));
    gap: var(--space-lg);
    align-items: start;
  }

  .stack {
    display: flex;
    flex-direction: column;
    gap: var(--space-lg);
    min-width: 0;
  }

  .row {
    display: flex;
    flex-wrap: wrap;
    align-items: center;
    gap: 10px;
  }

  .tight {
    gap: 6px;
  }

  .grid-2 {
    display: grid;
    grid-template-columns: repeat(auto-fit, minmax(200px, 1fr));
    gap: var(--space-md);
    align-items: start;
  }

  .padded {
    padding: var(--space-lg);
  }

  .swatches {
    display: grid;
    grid-template-columns: repeat(auto-fill, minmax(min(240px, 100%), 1fr));
    gap: var(--space-md);
  }

  .swatch {
    display: flex;
    align-items: flex-start;
    gap: 10px;
    min-width: 0;
  }

  .swatch-color {
    flex: none;
    width: 40px;
    height: 40px;
    border: 1px solid var(--color-border-strong);
    border-radius: var(--radius-control);
  }

  .swatch-text {
    display: flex;
    flex-direction: column;
    gap: 1px;
    min-width: 0;
  }

  .foundation-grid {
    display: grid;
    grid-template-columns: repeat(auto-fit, minmax(min(520px, 100%), 1fr));
    gap: var(--space-xl);
    align-items: start;
  }

  .space-row {
    display: grid;
    grid-template-columns: 110px 192px minmax(0, 1fr);
    align-items: center;
    gap: var(--space-md);
  }

  .space-bar {
    height: 10px;
    border-radius: 3px;
    background: var(--color-accent-background);
    border: 1px solid var(--color-accent-border);
  }

  .radii {
    display: flex;
    flex-wrap: wrap;
    gap: var(--space-lg);
  }

  .radius-cell {
    display: flex;
    flex-direction: column;
    gap: 4px;
  }

  .radius-box {
    width: 64px;
    height: 44px;
    border: 1px solid var(--color-border-strong);
    background: var(--color-surface-raised);
  }

  .elevation {
    display: grid;
    place-items: center;
    width: 180px;
    height: 72px;
    border: 1px solid var(--color-border);
    border-radius: var(--radius-card);
    background: var(--color-surface-raised);
  }

  .floating {
    box-shadow: var(--shadow-floating);
  }

  .brand-row {
    gap: var(--space-lg);
    margin-bottom: var(--space-lg);
  }

  .type-scale {
    display: flex;
    flex-direction: column;
    border-top: 1px solid var(--color-border);
  }

  .type-row {
    display: grid;
    grid-template-columns: 120px minmax(0, 1fr) 220px;
    align-items: center;
    gap: var(--space-lg);
    padding: 10px 0;
    border-bottom: 1px solid var(--color-border);
  }

  .icons {
    display: grid;
    grid-template-columns: repeat(auto-fill, minmax(120px, 1fr));
    gap: var(--space-sm);
  }

  .icon-cell {
    display: flex;
    flex-direction: column;
    align-items: center;
    gap: 8px;
    padding: 14px 6px;
    border-radius: 9px;
    border: 1px solid var(--color-border);
    color: var(--color-text);
  }

  .nav-demo {
    width: 248px;
    padding: 4px 12px;
    border-radius: var(--radius-node);
    background: var(--color-sidebar);
  }
</style>
