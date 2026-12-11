<script lang="ts">
  import { goto } from '$app/navigation';
  import Button from '$lib/components/buttons/Button.svelte';
  import KeyValueList from '$lib/components/data/KeyValueList.svelte';
  import Banner from '$lib/components/feedback/Banner.svelte';
  import ErrorBanner from '$lib/components/feedback/ErrorBanner.svelte';
  import ProgressBar from '$lib/components/feedback/ProgressBar.svelte';
  import Field from '$lib/components/inputs/Field.svelte';
  import Fieldset from '$lib/components/inputs/Fieldset.svelte';
  import OptionCard from '$lib/components/inputs/OptionCard.svelte';
  import SegmentedControl from '$lib/components/inputs/SegmentedControl.svelte';
  import Switch from '$lib/components/inputs/Switch.svelte';
  import TextInput from '$lib/components/inputs/TextInput.svelte';
  import FormSteps from '$lib/components/navigation/FormSteps.svelte';
  import Modal from '$lib/components/overlays/Modal.svelte';
  import CheckRow, { type CheckRowStatus } from '$lib/components/patterns/CheckRow.svelte';
  import ResultBox from '$lib/components/patterns/ResultBox.svelte';
  import SettingRow from '$lib/components/patterns/SettingRow.svelte';
  import SnippetTabs from '$lib/components/patterns/SnippetTabs.svelte';
  import Badge from '$lib/components/status/Badge.svelte';
  import { toApiError, type ApiError } from '$lib/api/errors';
  import { endpointTone, routeTone } from '$lib/features/presentation';
  import { t } from '$lib/i18n/index.svelte';
  import { mutationsLocked, profileRecovering, submit } from '$lib/state/operations.svelte';
  import {
    addProfile,
    profileRoute,
    profilesState,
    refreshProfiles,
    routeStateOf
  } from '$lib/state/profiles.svelte';
  import {
    addProxyEndpoint,
    endpointsFor,
    endpointsState,
    shownState
  } from '$lib/state/proxy-endpoints.svelte';
  import {
    endpointRecoveryAllowsStart,
    policyFor,
    refreshPolicies
  } from '$lib/state/recovery-policies.svelte';
  import { hideLater } from '$lib/state/secrets';
  import { operationKind } from '$lib/types/operations';
  import {
    nameFits,
    nameLengthRange,
    nameTooLong,
    routeKind,
    routeSupported,
    routeTopologies,
    routeTransport,
    supportsAutomaticRecovery,
    trimName,
    type RouteDefinition
  } from '$lib/types/profile';
  import {
    endpointState,
    proxyPortRange,
    proxyProtocol,
    proxyProtocols,
    proxyUrlSchemes,
    type EndpointAuthentication,
    type ProxyProtocol
  } from '$lib/types/proxy-endpoints';
  import { routeState } from '$lib/types/routes';

  let {
    open,
    preferredProfileId,
    onclose,
    oncreated,
    ontest,
    oncredentials
  }: {
    open: boolean;
    preferredProfileId?: string;
    onclose: () => void;
    oncreated: (endpointId: string, tab: 'overview' | 'connection' | 'diagnostics') => void;
    ontest: (endpointId: string) => void;
    oncredentials: (endpointId: string) => void;
  } = $props();

  const profiles = profilesState();
  const endpoints = endpointsState();
  const items = $derived(endpoints.view?.items ?? []);

  const wizardSteps = ['basics', 'routing', 'security', 'verification', 'review'] as const;
  type WizardStep = (typeof wizardSteps)[number] | 'done';
  type RouteMode = 'existing' | 'new';

  let step = $state<WizardStep>('basics');
  let visited = $state(0);
  let routeMode = $state<RouteMode>('existing');
  let newProfileName = $state('');
  let newTopology = $state<RouteDefinition['topology']>('single_hop');
  let verifying = $state(false);
  let checkedRoute = $state(false);
  let saving = $state(false);
  let createError = $state<ApiError | null>(null);
  let createdId = $state<string>();
  let createdPort = $state(1080);
  let createdProto = $state<ProxyProtocol>(proxyProtocol.socks5);
  let createdName = $state('');
  let username = $state('');
  let password = $state('');
  let showPassword = $state(false);

  $effect(() => {
    if (showPassword) return hideLater(() => (showPassword = false));
  });
  const encoder = new TextEncoder();

  function validCredential(value: string): boolean {
    return (
      value.length > 0 &&
      encoder.encode(value).length <= 255 &&
      !/[\u0000-\u001f\u007f-\u009f]/u.test(value)
    );
  }

  const usernameValid = $derived(validCredential(username) && !username.includes(':'));
  const passwordValid = $derived(validCredential(password));

  let draft = $state({
    name: '',
    profileId: '',
    protocol: proxyProtocol.socks5 as ProxyProtocol,
    port: '1080',
    bind: '127.0.0.1' as '127.0.0.1' | '0.0.0.0',
    auth: 'password' as 'password' | 'none',
    credentialMode: 'random' as 'random' | 'custom'
  });

  function nextPortFor(protocol: ProxyProtocol): string {
    const occupied = new Set(items.map((item) => item.port));
    let next = protocol === proxyProtocol.socks5 ? 1080 : 8080;
    while (occupied.has(next) && next < proxyPortRange.max) next++;
    return occupied.has(next) ? '' : String(next);
  }

  let wasOpen = false;
  $effect(() => {
    if (open && !wasOpen) {
      wasOpen = true;
      void refreshPolicies();
      const supported = profiles.profiles.filter((profile) => routeSupported(profile.route));
      const preferred =
        supported.find((profile) => routeStateOf(profile.id) === routeState.ready) ?? supported[0];
      draft = {
        name: '',
        profileId: preferredProfileId ?? preferred?.id ?? profiles.profiles[0]?.id ?? '',
        protocol: proxyProtocol.socks5,
        port: nextPortFor(proxyProtocol.socks5),
        bind: '127.0.0.1',
        auth: 'password',
        credentialMode: 'random'
      };
      routeMode = draft.profileId ? 'existing' : 'new';
      newProfileName = '';
      newTopology = 'single_hop';
      visited = 0;
      step = 'basics';
      checkedRoute = false;
      createError = null;
      createdId = undefined;
    } else if (!open) {
      wasOpen = false;
      username = '';
      password = '';
      showPassword = false;
    }
  });

  function chooseProtocol(protocol: ProxyProtocol): void {
    if (!draft.port || String(draft.port) === nextPortFor(draft.protocol)) {
      draft.port = nextPortFor(protocol);
    }
    draft.protocol = protocol;
  }

  const port = $derived(Number(draft.port));
  const draftProfile = $derived(
    profiles.profiles.find((profile) => profile.id === draft.profileId)
  );
  const nameTaken = $derived(
    items.some((e) => e.name.toLowerCase() === trimName(draft.name).toLowerCase())
  );
  const portInvalid = $derived(
    draft.port.trim() !== '' &&
      (!Number.isInteger(port) || port < proxyPortRange.min || port > proxyPortRange.max)
  );
  const portTaken = $derived(
    draft.port !== '' && !portInvalid && items.some((e) => e.port === port)
  );
  const basicsValid = $derived(
    nameFits(draft.name) &&
      !nameTaken &&
      !portTaken &&
      !portInvalid &&
      Number.isInteger(port) &&
      port >= proxyPortRange.min &&
      port <= proxyPortRange.max &&
      (draft.auth === 'none'
        ? draft.bind === '127.0.0.1'
        : draft.credentialMode === 'random' || (usernameValid && passwordValid))
  );
  const authenticationLabel = $derived(
    draft.auth === 'none'
      ? t('endpoints.wizard.authNone')
      : `${t('endpoints.wizard.authPassword')} · ${t(
          draft.credentialMode === 'random'
            ? 'endpoints.wizard.authRandom'
            : 'endpoints.wizard.authCustom'
        )}`
  );
  const newProfileTaken = $derived(
    profiles.profiles.some(
      (profile) => profile.name.toLowerCase() === trimName(newProfileName).toLowerCase()
    )
  );
  const routeValid = $derived(
    routeMode === 'existing' ? Boolean(draftProfile) : nameFits(newProfileName) && !newProfileTaken
  );
  const draftValid = $derived(basicsValid && routeValid);
  const route = $derived(
    draftProfile && routeMode === 'existing' ? profileRoute(draftProfile.id) : undefined
  );
  const readiness = $derived(
    draftProfile && routeMode === 'existing'
      ? routeStateOf(draftProfile.id)
      : routeState.disconnected
  );
  const canActivate = $derived(
    checkedRoute &&
      readiness === routeState.ready &&
      !mutationsLocked() &&
      Boolean(
        draftProfile &&
        routeSupported(draftProfile.route) &&
        !profileRecovering(draftProfile.id) &&
        endpointRecoveryAllowsStart(draftProfile)
      )
  );

  const verificationChecks = $derived.by(() => {
    const isNew = routeMode === 'new';
    const raw = [
      {
        title: t('profiles.isolation'),
        passed: Boolean(route?.tunnel?.namespace),
        desc: route?.tunnel?.namespace
          ? t('endpoints.wizard.checkNsPass', { ns: route.tunnel.namespace })
          : t('endpoints.wizard.checkNsPending')
      },
      {
        title: t('profiles.route'),
        passed: readiness === routeState.ready,
        desc: isNew ? t('endpoints.wizard.checkNewProfile') : t(`routes.state.${readiness}`)
      },
      {
        title: t('profiles.uniqueIp'),
        passed: Boolean(route?.reservation?.egress_ipv4),
        desc: route?.reservation?.egress_ipv4
          ? t('endpoints.wizard.checkIpPass', { ip: route.reservation.egress_ipv4 })
          : t('profiles.egress.none')
      },
      {
        title: t('profiles.lease'),
        passed: route?.lease?.prepared === true,
        desc: route?.lease?.prepared
          ? t('profiles.lease.prepared')
          : t('profiles.lease.notPrepared')
      },
      {
        title: t('profiles.monitor'),
        passed: route?.lease?.monitor_healthy === true,
        desc: route?.lease?.monitor_healthy
          ? t('profiles.monitor.healthy')
          : t('profiles.monitor.unhealthy')
      }
    ];
    return raw.map((item) => {
      let status: CheckRowStatus = 'pending';
      if (verifying) status = 'running';
      else if (checkedRoute) status = item.passed ? 'pass' : isNew ? 'skip' : 'fail';
      return { ...item, status };
    });
  });

  const passedCount = $derived(verificationChecks.filter((item) => item.status === 'pass').length);
  const verifyProgress = $derived(
    verifying
      ? undefined
      : checkedRoute
        ? Math.round((passedCount / verificationChecks.length) * 100)
        : 0
  );
  const verificationFailed = $derived(
    checkedRoute && !verifying && verificationChecks.some((item) => item.status === 'fail')
  );

  const stepIndex = $derived(step === 'done' ? wizardSteps.length : wizardSteps.indexOf(step));
  const steps = $derived(
    wizardSteps.map((value, index) => ({
      value,
      label: t(`endpoints.wizard.${value}`),
      description: t(`endpoints.wizard.${value}.hint`),
      done:
        index < stepIndex && index < visited && !(value === 'verification' && verificationFailed),
      failed: value === 'verification' && verificationFailed,
      disabled: index > visited || saving || verifying || step === 'done'
    }))
  );

  const protocolOptions = $derived(
    proxyProtocols.map((value) => ({
      value,
      label: t(`endpoints.protocol.${value}`),
      description: t(`endpoints.protocolHint.${value}`)
    }))
  );

  const createdEndpoint = $derived(
    createdId ? items.find((item) => item.endpoint_id === createdId) : undefined
  );
  const canTestCreated = $derived(
    createdEndpoint && shownState(createdEndpoint) === endpointState.ready && !mutationsLocked()
  );
  const createdUrl = $derived(`${proxyUrlSchemes[createdProto]}://127.0.0.1:${createdPort}`);

  function chooseStep(next: (typeof wizardSteps)[number]): void {
    if (step === 'done') return;
    step = next;
    visited = Math.max(visited, wizardSteps.indexOf(next));
    createError = null;
  }

  function reviseRoute(): void {
    checkedRoute = false;
    visited = Math.min(visited, 2);
  }

  async function verifyRoute(): Promise<void> {
    verifying = true;
    try {
      await Promise.all([refreshProfiles(), refreshPolicies()]);
      checkedRoute = true;
    } finally {
      verifying = false;
    }
  }

  async function create(activate: boolean): Promise<void> {
    if (!draftValid || saving || (activate && !canActivate)) return;
    saving = true;
    createError = null;
    try {
      if (routeMode === 'new') {
        const name = trimName(newProfileName);
        const created = await addProfile(name, {
          topology: newTopology,
          transport: routeTransport.direct
        });
        const id = created?.id ?? profiles.profiles.find((profile) => profile.name === name)?.id;
        if (!id) return;
        draft.profileId = id;
        routeMode = 'existing';
      }
      const trimmedName = trimName(draft.name);
      const authentication: EndpointAuthentication =
        draft.auth === 'none'
          ? { mode: 'none' }
          : draft.credentialMode === 'custom'
            ? { mode: 'custom', username, password }
            : { mode: 'random' };
      const endpoint = await addProxyEndpoint({
        name: trimmedName,
        protocol: draft.protocol,
        profile_id: draft.profileId,
        port,
        authentication
      });
      const endpointId =
        endpoint?.id ??
        items.find(
          (item) =>
            item.name === trimmedName && item.profile_id === draft.profileId && item.port === port
        )?.endpoint_id;
      createdId = endpointId;
      createdName = trimmedName;
      createdPort = port;
      createdProto = draft.protocol;
      username = '';
      password = '';
      showPassword = false;
      step = 'done';
      if (endpointId && activate) {
        await submit({ kind: operationKind.startEndpoint, endpoint_id: endpointId });
      }
    } catch (error) {
      createError = toApiError(error);
    } finally {
      saving = false;
    }
  }

  const stepLabelText = $derived(
    step === 'done'
      ? t('common.done')
      : t('endpoints.wizard.stepOf', { step: stepIndex + 1, total: wizardSteps.length })
  );
  const stepTitleText = $derived(
    step === 'done' ? t('endpoints.wizard.createdTitle') : t(`endpoints.wizard.${step}`)
  );
  const stepDescText = $derived(
    step === 'done' ? t('endpoints.wizard.createdBody') : t(`endpoints.wizard.${step}.hint`)
  );
</script>

<Modal
  {open}
  title={t('endpoints.createTitle')}
  stepLabel={stepLabelText}
  stepTitle={stepTitleText}
  stepDescription={stepDescText}
  dismissible={!saving && !verifying}
  {onclose}
>
  {#snippet side()}
    <FormSteps
      overline={t('endpoints.createTitle')}
      label={t('endpoints.wizard.title')}
      note={t('endpoints.wizard.lockNote')}
      {steps}
      current={step === 'done' ? 'review' : step}
      onchange={chooseStep}
    />
  {/snippet}

  <form id="endpoint-form" class="form" onsubmit={(event) => event.preventDefault()}>
    {#if step === 'basics'}
      <Field
        label={t('endpoints.name')}
        for="endpoint-name"
        hint={t('profiles.nameHint')}
        error={nameTaken
          ? t('endpoints.nameTaken')
          : nameTooLong(draft.name)
            ? t('profiles.nameTooLong', { max: nameLengthRange.max })
            : undefined}
      >
        <TextInput
          id="endpoint-name"
          bind:value={draft.name}
          invalid={nameTaken || nameTooLong(draft.name)}
          placeholder={t('endpoints.wizard.namePlaceholder')}
          autocomplete="off"
        />
      </Field>

      <Fieldset legend={t('endpoints.protocol')}>
        <div class="grid-2">
          {#each protocolOptions as option (option.value)}
            <OptionCard
              name="endpoint-protocol"
              value={option.value}
              title={option.label}
              description={option.description}
              checked={draft.protocol === option.value}
              onchange={() => chooseProtocol(option.value)}
            />
          {/each}
        </div>
      </Fieldset>

      <div class="listen-row">
        <div class="listen-col">
          <span class="text-label">{t('endpoints.listen')}</span>
          <SegmentedControl
            label={t('endpoints.listen')}
            value={draft.bind}
            options={[
              { value: '127.0.0.1', label: t('endpoints.wizard.bindLoopback') },
              { value: '0.0.0.0', label: t('endpoints.wizard.bindAll'), disabled: true }
            ]}
          />
          <span class="text-caption">{t('endpoints.wizard.bindHint')}</span>
        </div>
        <div class="port-col">
          <Field
            label={t('endpoints.port')}
            for="endpoint-port"
            hint={t('endpoints.portHint', { min: proxyPortRange.min, max: proxyPortRange.max })}
            error={portTaken
              ? t('endpoints.portTaken')
              : portInvalid
                ? t('endpoints.wizard.portInvalid')
                : undefined}
          >
            <TextInput
              id="endpoint-port"
              mono
              invalid={portTaken || portInvalid}
              inputmode="numeric"
              bind:value={draft.port}
            />
          </Field>
        </div>
      </div>

      <Fieldset legend={t('endpoints.authentication')}>
        <div class="grid-2">
          <OptionCard
            name="endpoint-auth"
            value="password"
            title={t('endpoints.wizard.authPassword')}
            description={t('endpoints.wizard.authPasswordHint')}
            bind:group={draft.auth}
          />
          <OptionCard
            name="endpoint-auth"
            value="none"
            title={t('endpoints.wizard.authNone')}
            description={t('endpoints.wizard.authNoneHint')}
            bind:group={draft.auth}
            disabled={draft.bind !== '127.0.0.1'}
          />
        </div>
        {#if draft.auth === 'password'}
          <div class="credential-settings">
            <div class="credential-controls">
              <SegmentedControl
                label={t('endpoints.wizard.credentialSetup')}
                options={[
                  { value: 'random', label: t('endpoints.wizard.authRandom') },
                  { value: 'custom', label: t('endpoints.wizard.authCustom') }
                ]}
                bind:value={draft.credentialMode}
              />
              {#if draft.credentialMode === 'random'}
                <span class="text-caption">{t('endpoints.wizard.authRandomHint')}</span>
              {/if}
            </div>
            {#if draft.credentialMode === 'custom'}
              <div class="grid-2">
                <Field
                  label={t('endpoints.username')}
                  for="endpoint-auth-username"
                  error={username && !usernameValid
                    ? t('endpoints.wizard.authUsernameInvalid')
                    : undefined}
                >
                  <TextInput
                    id="endpoint-auth-username"
                    bind:value={username}
                    invalid={Boolean(username && !usernameValid)}
                    aria-describedby={username && !usernameValid
                      ? 'endpoint-auth-username-message'
                      : undefined}
                    maxlength={255}
                    autocomplete="off"
                    spellcheck={false}
                  />
                </Field>
                <Field
                  label={t('endpoints.password')}
                  for="endpoint-auth-password"
                  error={password && !passwordValid
                    ? t('endpoints.wizard.authPasswordInvalid')
                    : undefined}
                >
                  <div class="password-field">
                    <TextInput
                      id="endpoint-auth-password"
                      type={showPassword ? 'text' : 'password'}
                      bind:value={password}
                      invalid={Boolean(password && !passwordValid)}
                      aria-describedby={password && !passwordValid
                        ? 'endpoint-auth-password-message'
                        : undefined}
                      maxlength={255}
                      autocomplete="new-password"
                      spellcheck={false}
                    />
                    <Button
                      variant="ghost"
                      icon={showPassword ? 'eye-off' : 'eye'}
                      label={t(showPassword ? 'endpoints.hidePassword' : 'endpoints.showPassword')}
                      aria-pressed={showPassword}
                      onclick={() => (showPassword = !showPassword)}
                    />
                  </div>
                </Field>
              </div>
            {/if}
          </div>
        {/if}
      </Fieldset>
    {:else if step === 'routing'}
      <div class="grid-2">
        <OptionCard
          name="route-mode"
          value="existing"
          title={t('endpoints.existingProfile')}
          description={t('endpoints.wizard.existingHint')}
          bind:group={routeMode}
          onchange={reviseRoute}
        />
        <OptionCard
          name="route-mode"
          value="new"
          title={t('profiles.create')}
          description={t('endpoints.wizard.newHint')}
          bind:group={routeMode}
          onchange={reviseRoute}
        />
      </div>

      {#if routeMode === 'existing'}
        {#if profiles.profiles.length === 0}
          <Banner tone="info" title={t('profiles.empty')} />
        {:else}
          <div class="profile-list" role="radiogroup" aria-label={t('endpoints.profile')}>
            {#each profiles.profiles as profile (profile.id)}
              {@const r = profileRoute(profile.id)}
              {@const st = routeStateOf(profile.id)}
              {@const sharedCount = endpointsFor(profile.id).length}
              <OptionCard
                name="endpoint-profile"
                value={profile.id}
                align="center"
                title={profile.name}
                meta={`${t(`profiles.route.${routeKind(profile.route)}`)} · ${r.reservation?.egress_ipv4 ?? t('profiles.egress.none')}`}
                note={!routeSupported(profile.route)
                  ? t('profiles.routeUnsupported')
                  : st === routeState.attention
                    ? t('endpoints.wizard.profileBlocked')
                    : sharedCount > 0
                      ? t('endpoints.wizard.profileShared', { count: sharedCount })
                      : t('endpoints.wizard.profileFree')}
                noteTone={!routeSupported(profile.route) || st === routeState.attention
                  ? 'critical'
                  : 'neutral'}
                bind:group={draft.profileId}
                onchange={reviseRoute}
              >
                {#snippet trailing()}
                  <Badge tone={routeTone[st]}>{t(`routes.state.${st}`)}</Badge>
                {/snippet}
              </OptionCard>
            {/each}
          </div>
        {/if}
      {:else}
        <Field
          label={t('profiles.name')}
          for="new-profile-name"
          hint={t('profiles.nameHint')}
          error={newProfileTaken
            ? t('profiles.nameTaken')
            : nameTooLong(newProfileName)
              ? t('profiles.nameTooLong', { max: nameLengthRange.max })
              : undefined}
        >
          <TextInput
            id="new-profile-name"
            bind:value={newProfileName}
            invalid={newProfileTaken || nameTooLong(newProfileName)}
            autocomplete="off"
          />
        </Field>
        <Fieldset legend={t('profiles.routeType')}>
          <div class="stack-sm">
            {#each routeTopologies as topo (topo)}
              <OptionCard
                name="new-profile-topology"
                value={topo}
                title={t(`profiles.route.${topo}`)}
                description={t(`profiles.routeHint.${topo}`)}
                bind:group={newTopology}
              />
            {/each}
          </div>
        </Fieldset>
        <Banner tone="info" title={t('endpoints.newProfileDraft')}>
          {t('endpoints.newProfileDraftBody')}
        </Banner>
      {/if}
    {:else if step === 'security'}
      <SettingRow
        boxed
        title={t('profiles.killSwitch')}
        description={t('endpoints.wizard.killSwitchHint')}
        lockLabel={t('common.alwaysOn')}
      >
        {#snippet control()}
          <Switch checked locked label={t('profiles.killSwitch')} />
        {/snippet}
      </SettingRow>
      <div class="settings-list">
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
          title={t('profiles.uniqueIp')}
          description={t('profiles.requirement.egress')}
          lockLabel={t('common.enforced')}
        />
        <SettingRow title={t('endpoints.authentication')} description={authenticationLabel} />
      </div>
    {:else if step === 'verification'}
      <ProgressBar value={verifyProgress} label={t('endpoints.wizard.verification')} />
      <div class="checks">
        {#each verificationChecks as check (check.title)}
          <CheckRow status={check.status} title={check.title} description={check.desc} />
        {/each}
      </div>
      {#if checkedRoute}
        <div class="verify-bar">
          <span class="text-caption">
            {t('endpoints.wizard.checksSummary', {
              passed: passedCount,
              total: verificationChecks.length
            })}
          </span>
          <Button size="sm" icon="refresh" busy={verifying} onclick={() => void verifyRoute()}>
            {t('endpoints.wizard.runAgain')}
          </Button>
        </div>
      {/if}
    {:else if step === 'review'}
      {#if canActivate}
        <ResultBox
          tone="success"
          title={t('endpoints.wizard.readyTitle')}
          description={t('endpoints.wizard.readyBody')}
          monoText={`${proxyUrlSchemes[draft.protocol]}://127.0.0.1:${draft.port}`}
        />
      {:else}
        <ResultBox
          tone="critical"
          title={t('endpoints.wizard.blockedTitle')}
          description={draftProfile &&
          !supportsAutomaticRecovery(draftProfile.route) &&
          policyFor(draftProfile.id)?.enabled
            ? t('profiles.recovery.unsupportedBody')
            : t('endpoints.verifyBlocked')}
        />
        <div class="stack-sm">
          <span class="text-label">{t('endpoints.wizard.remedyTitle')}</span>
          <div class="remedy-row">
            <div class="remedy-copy">
              <strong>{t('endpoints.wizard.changeRoute')}</strong>
              <span class="text-caption">{t('endpoints.wizard.changeRouteHint')}</span>
            </div>
            <Button size="sm" onclick={() => chooseStep('routing')}>
              {t('endpoints.wizard.changeRouteBtn')}
            </Button>
          </div>
          <div class="remedy-row">
            <div class="remedy-copy">
              <strong>{t('endpoints.verifyRoute')}</strong>
              <span class="text-caption">{t('endpoints.wizard.reverifyHint')}</span>
            </div>
            <Button size="sm" onclick={() => chooseStep('verification')}>
              {t('endpoints.wizard.runAgain')}
            </Button>
          </div>
          {#if draftProfile}
            <div class="remedy-row">
              <div class="remedy-copy">
                <strong>{t('profiles.details')}</strong>
                <span class="text-caption">{draftProfile.name}</span>
              </div>
              <Button
                size="sm"
                onclick={() => {
                  onclose();
                  void goto(`/profiles?profile=${encodeURIComponent(draftProfile.id)}`);
                }}
              >
                {t('topology.openResource')}
              </Button>
            </div>
          {/if}
        </div>
      {/if}

      <KeyValueList
        items={[
          { label: t('endpoints.name'), value: trimName(draft.name) },
          {
            label: t('endpoints.listen'),
            value: `${proxyUrlSchemes[draft.protocol]}://127.0.0.1:${draft.port}`,
            mono: true
          },
          { label: t('endpoints.protocol'), value: t(`endpoints.protocol.${draft.protocol}`) },
          { label: t('endpoints.authentication'), value: authenticationLabel },
          {
            label: t('endpoints.profile'),
            value:
              routeMode === 'new'
                ? trimName(newProfileName)
                : (draftProfile?.name ?? t('common.empty'))
          },
          {
            label: t('profiles.egress'),
            value: route?.reservation?.egress_ipv4 ?? t('profiles.egress.none'),
            mono: true
          },
          { label: t('profiles.killSwitch'), value: t('common.enforced') },
          {
            label: t('profiles.dnsPolicy'),
            value: `${t('profiles.dnsThroughRoute')} · ${t('profiles.ipv4ProxyOnly')}`
          }
        ]}
      />
    {:else}
      {@const liveState = createdEndpoint ? shownState(createdEndpoint) : 'stopped'}
      <ResultBox tone="success" title={createdName} monoText={createdUrl}>
        {#snippet trailing()}
          <Badge tone={endpointTone[liveState]}>{t(`endpoints.state.${liveState}`)}</Badge>
        {/snippet}
      </ResultBox>

      <div class="stack-sm">
        <span class="text-label">{t('snippets.title')}</span>
        <SnippetTabs
          protocol={createdProto}
          host="127.0.0.1"
          port={createdPort}
          endpointId={createdId ?? 'endpoint'}
          noAuthentication={draft.auth === 'none'}
        />
      </div>

      <KeyValueList
        items={[
          {
            label: t('endpoints.wizard.hostnameNoteLabel'),
            value: t('endpoints.wizard.hostnameNote')
          },
          {
            label: t('endpoints.authentication'),
            value:
              draft.auth === 'none' ? authenticationLabel : t('endpoints.wizard.credentialsNote')
          }
        ]}
      />
    {/if}

    {#if createError}<ErrorBanner error={createError} />{/if}
  </form>

  {#snippet footerStart()}
    {#if step !== 'basics' && step !== 'done'}
      <Button
        variant="ghost"
        disabled={saving || verifying}
        onclick={() => chooseStep(wizardSteps[stepIndex - 1])}
      >
        {t('common.back')}
      </Button>
    {/if}
  {/snippet}

  {#snippet footer()}
    {#if step === 'done'}
      {#if createdId}
        {@const id = createdId}
        {#if draft.auth === 'password'}
          <Button icon="lock" onclick={() => oncredentials(id)}>{t('endpoints.credentials')}</Button
          >
        {/if}
        <Button onclick={() => oncreated(id, 'connection')}>
          {t('endpoints.wizard.openEndpoint')}
        </Button>
      {/if}
      <Button onclick={onclose}>{t('common.done')}</Button>
      {#if createdId}
        {@const id = createdId}
        <Button
          variant="primary"
          icon="activity"
          disabled={!canTestCreated}
          title={canTestCreated ? undefined : t('endpoints.checkNeedsReady')}
          onclick={() => ontest(id)}
        >
          {t('endpoints.check')}
        </Button>
      {/if}
    {:else}
      <Button disabled={saving || verifying} onclick={onclose}>{t('common.cancel')}</Button>
      {#if step === 'review'}
        <Button
          variant={canActivate ? 'secondary' : 'primary'}
          busy={saving}
          disabled={!draftValid}
          onclick={() => void create(false)}
        >
          {t('endpoints.saveStopped')}
        </Button>
        <Button
          variant="primary"
          icon="play"
          disabled={!draftValid || !canActivate || saving}
          onclick={() => void create(true)}
        >
          {t('endpoints.activate')}
        </Button>
      {:else}
        <Button
          variant="primary"
          trailingIcon="arrow-right"
          disabled={verifying ||
            (step === 'basics' && !basicsValid) ||
            (step === 'routing' && !routeValid)}
          onclick={() => {
            if (step === 'security' && !checkedRoute) void verifyRoute();
            chooseStep(wizardSteps[stepIndex + 1]);
          }}
        >
          {t(step === 'security' ? 'endpoints.verifyRoute' : 'common.continue')}
        </Button>
      {/if}
    {/if}
  {/snippet}
</Modal>

<style>
  .credential-settings {
    display: grid;
    gap: 10px;
    margin-top: 10px;
  }

  .credential-controls {
    display: flex;
    flex-wrap: wrap;
    align-items: center;
    gap: 10px;
  }

  .password-field {
    display: flex;
    gap: 6px;
    align-items: center;
  }

  .form {
    display: flex;
    flex-direction: column;
    gap: 18px;
  }

  .grid-2 {
    display: grid;
    grid-template-columns: repeat(2, minmax(0, 1fr));
    gap: 10px;
  }

  .listen-row {
    display: flex;
    align-items: flex-start;
    gap: 16px;
    flex-wrap: wrap;
  }

  .listen-col {
    display: flex;
    flex-direction: column;
    gap: 6px;
  }

  .port-col {
    width: 150px;
  }

  .profile-list,
  .stack-sm {
    display: flex;
    flex-direction: column;
    gap: 8px;
  }

  .settings-list,
  .checks {
    display: flex;
    flex-direction: column;
  }

  .verify-bar {
    display: flex;
    align-items: center;
    justify-content: space-between;
    gap: 10px;
  }

  .remedy-row {
    display: flex;
    align-items: center;
    gap: 12px;
    padding: 12px 14px;
    border: 1px solid var(--color-border-strong);
    border-radius: var(--radius-node);
    background: var(--color-surface);
  }

  .remedy-copy {
    display: flex;
    flex: 1 1 auto;
    flex-direction: column;
    gap: 2px;
    min-width: 0;
  }

  @media (max-width: 680px) {
    .grid-2 {
      grid-template-columns: minmax(0, 1fr);
    }
  }
</style>
