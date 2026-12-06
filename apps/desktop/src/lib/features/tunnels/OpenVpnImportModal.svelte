<script lang="ts">
  import Button from '$lib/components/buttons/Button.svelte';
  import Modal from '$lib/components/overlays/Modal.svelte';
  import { t } from '$lib/i18n/index.svelte';

  let {
    open,
    onclose,
    onwireguard
  }: {
    open: boolean;
    onclose: () => void;
    onwireguard: () => void;
  } = $props();
</script>

<Modal
  {open}
  tone="info"
  icon="upload"
  title={t('tunnels.ovpn.title')}
  description={t('tunnels.openVpnUnavailable')}
  {onclose}
>
  {#snippet footer()}
    <Button onclick={onclose}>{t('common.close')}</Button>
    <Button variant="primary" icon="plus" onclick={onwireguard}>
      {t('tunnels.addWireGuard')}
    </Button>
  {/snippet}
</Modal>
