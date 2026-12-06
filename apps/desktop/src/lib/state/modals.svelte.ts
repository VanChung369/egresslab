import type { RoutingProfile } from '$lib/types/profile';

export type ProfileEditorStep = 'basics' | 'routing' | 'recovery';

export type ActiveModal =
  | { kind: 'proxy'; preferredProfileId?: string }
  | { kind: 'wireguard' }
  | { kind: 'openvpn' }
  | { kind: 'profile'; profile?: RoutingProfile; step?: ProfileEditorStep };

let current = $state<ActiveModal | null>(null);

export function activeModal(): ActiveModal | null {
  return current;
}

export function openCreateProxy(preferredProfileId?: string): void {
  current = { kind: 'proxy', preferredProfileId };
}

export function openAddWireGuard(): void {
  current = { kind: 'wireguard' };
}

export function openImportOpenVpn(): void {
  current = { kind: 'openvpn' };
}

export function openProfileEditor(profile?: RoutingProfile, step?: ProfileEditorStep): void {
  current = { kind: 'profile', profile, step };
}

export function closeModal(): void {
  current = null;
}
