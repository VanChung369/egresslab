<script lang="ts">
  import CodeBlock from '$lib/components/data/CodeBlock.svelte';
  import Tabs from '$lib/components/data/Tabs.svelte';
  import CopyButton from '$lib/components/status/CopyButton.svelte';
  import { t } from '$lib/i18n/index.svelte';
  import { proxyProtocol, proxyUrlSchemes, type ProxyProtocol } from '$lib/types/proxy-endpoints';

  type SnippetTab = 'curl' | 'env' | 'python' | 'chromium';

  let {
    protocol,
    host,
    port,
    endpointId,
    username = '<username>',
    noAuthentication = false
  }: {
    protocol: ProxyProtocol | string;
    host: string;
    port: number;
    endpointId: string;
    username?: string;
    noAuthentication?: boolean;
  } = $props();

  let active = $state<SnippetTab>('curl');

  const isSocks = $derived(protocol === proxyProtocol.socks5);
  const scheme = $derived(
    protocol === proxyProtocol.httpConnect
      ? proxyUrlSchemes[proxyProtocol.httpConnect]
      : proxyUrlSchemes[proxyProtocol.socks5]
  );
  const hp = $derived(`${host}:${port}`);
  const proxyUrl = $derived(
    noAuthentication ? `${scheme}://${hp}` : `${scheme}://${username}:$EGRESS_PASS@${hp}`
  );

  const code = $derived.by(() => {
    const header = noAuthentication
      ? ''
      : `# ${t('snippets.secretComment', { id: endpointId })}\nexport EGRESS_PASS="<password>"\n\n`;
    if (active === 'curl') {
      return isSocks || noAuthentication
        ? `${header}curl --proxy "${proxyUrl}" https://example.com/`
        : `${header}curl --proxy "http://${hp}" \\\n     --proxy-user "${username}:$EGRESS_PASS" \\\n     https://example.com/`;
    }
    if (active === 'env') {
      return isSocks
        ? `${header}export ALL_PROXY="${proxyUrl}"\nexport NO_PROXY="localhost,127.0.0.1"`
        : `${header}export HTTPS_PROXY="${proxyUrl}"\nexport HTTP_PROXY="${proxyUrl}"\nexport NO_PROXY="localhost,127.0.0.1"`;
    }
    if (active === 'python') {
      return (
        `# pip install "requests[socks]"\n` +
        (noAuthentication
          ? `import requests\n\nproxy = "${proxyUrl}"\n`
          : `import os, requests\n\nsecret = os.environ["EGRESS_PASS"]\nproxy = f"${scheme}://${username}:{secret}@${hp}"\n`) +
        `r = requests.get("https://example.com/", proxies={"http": proxy, "https": proxy}, timeout=15)\n` +
        `print(r.status_code)`
      );
    }
    const browserScheme = isSocks ? 'socks5' : 'http';
    const note = isSocks ? `\n\n# ${t('snippets.chromiumSocksNote')}` : '';
    return (
      `chromium \\\n` +
      `  --proxy-server="${browserScheme}://${hp}" \\\n` +
      `  --host-resolver-rules="MAP * ~NOTFOUND , EXCLUDE 127.0.0.1"${note}`
    );
  });

  const tabs = $derived([
    { value: 'curl' as const, label: t('snippets.tab.curl') },
    { value: 'env' as const, label: t('snippets.tab.env') },
    { value: 'python' as const, label: t('snippets.tab.python') },
    { value: 'chromium' as const, label: t('snippets.tab.chromium') }
  ]);
</script>

<div class="snippets">
  <Tabs bind:value={active} {tabs} label={t('snippets.title')} />
  <div class="code-wrap">
    <CodeBlock>{code}</CodeBlock>
    <div class="copy-float">
      <CopyButton value={code} label={t('snippets.copy')} />
    </div>
  </div>
</div>

<style>
  .snippets {
    display: flex;
    flex-direction: column;
    gap: 10px;
    min-width: 0;
  }

  .code-wrap {
    position: relative;
  }

  .code-wrap :global(pre.code) {
    white-space: pre-wrap;
    word-break: break-all;
    padding-right: 40px;
  }

  .copy-float {
    position: absolute;
    top: 8px;
    right: 8px;
    border-radius: 6px;
    background: var(--color-surface);
    border: 1px solid var(--color-border);
  }
</style>
