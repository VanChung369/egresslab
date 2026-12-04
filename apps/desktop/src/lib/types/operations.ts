export const operationKinds = [
  'trust_runtime',
  'untrust_runtime',
  'connect_profile',
  'disconnect_profile',
  'unbind_profile',
  'start_endpoint',
  'stop_endpoint',
  'import_wireguard'
] as const;

export type OperationKind = (typeof operationKinds)[number];

export const operationStatuses = [
  'queued',
  'running',
  'succeeded',
  'failed',
  'uncertain',
  'interrupted'
] as const;

export type OperationStatus = (typeof operationStatuses)[number];

export type Operation = {
  id: string;
  kind: OperationKind;
  status: OperationStatus;
  profile_id?: string;
  runtime_id?: string;
  stage_id?: string;
  endpoint_id?: string;
  step: string;
  error_code?: string;
  created_at: string;
  started_at?: string;
  completed_at?: string;
};

export const trustableProviders = ['wsl', 'lima'] as const;

export type TrustableProvider = (typeof trustableProviders)[number];

export const isTrustable = (provider: string | undefined): provider is TrustableProvider =>
  trustableProviders.some((p) => p === provider);

export const runtimeTargetPattern = /^[A-Za-z0-9][A-Za-z0-9_.-]{0,63}$/;

export type OperationRequest =
  | { kind: 'trust_runtime'; provider: TrustableProvider; target: string }
  | { kind: 'untrust_runtime'; runtime_id: string }
  | { kind: 'connect_profile'; profile_id: string; runtime_id: string }
  | { kind: 'disconnect_profile'; profile_id: string }
  | { kind: 'unbind_profile'; profile_id: string }
  | { kind: 'start_endpoint'; endpoint_id: string }
  | { kind: 'stop_endpoint'; endpoint_id: string };

export const endpointKinds: readonly OperationKind[] = ['start_endpoint', 'stop_endpoint'];

export const runtimeKinds: readonly OperationKind[] = ['trust_runtime', 'untrust_runtime'];

export const isActive = (op: Operation) => op.status === 'queued' || op.status === 'running';
