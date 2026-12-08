import { runtimeProvider } from './runtime';
import type { RouteStageRole } from './profile';

export const operationKind = {
  trustRuntime: 'trust_runtime',
  untrustRuntime: 'untrust_runtime',
  connectProfile: 'connect_profile',
  connectMonitoredRoute: 'connect_monitored_route',
  reconnectProfile: 'reconnect_profile',
  disconnectProfile: 'disconnect_profile',
  unbindProfile: 'unbind_profile',
  startEndpoint: 'start_endpoint',
  stopEndpoint: 'stop_endpoint',
  importWireguard: 'import_wireguard',
  deleteProfile: 'delete_profile',
  rotateCredentials: 'rotate_credentials',
  recoverProfile: 'recover_profile',
  startProfileEndpoints: 'start_profile_endpoints',
  stopProfileEndpoints: 'stop_profile_endpoints',
  checkConnection: 'check_connection'
} as const;

export const operationKinds = Object.values(operationKind);

export type OperationKind = (typeof operationKinds)[number];

export const operationStatus = {
  queued: 'queued',
  running: 'running',
  succeeded: 'succeeded',
  failed: 'failed',
  uncertain: 'uncertain',
  interrupted: 'interrupted'
} as const;

export const operationStatuses = Object.values(operationStatus);

export type OperationStatus = (typeof operationStatuses)[number];

export type Operation = {
  id: string;
  kind: OperationKind;
  status: OperationStatus;
  profile_id?: string;
  runtime_id?: string;
  stage_id?: string;
  stage_role?: RouteStageRole;
  endpoint_id?: string;
  egress_ip?: string;
  attempt?: number;
  attempt_limit?: number;
  step: string;
  error_code?: string;
  created_at: string;
  started_at?: string;
  completed_at?: string;
};

export const trustableProviders = [runtimeProvider.wsl, runtimeProvider.lima] as const;

export type TrustableProvider = (typeof trustableProviders)[number];

export const isTrustable = (provider: string | undefined): provider is TrustableProvider =>
  trustableProviders.some((p) => p === provider);

export const runtimeTargetPattern = /^[A-Za-z0-9][A-Za-z0-9_.-]{0,63}$/;

type Kind = typeof operationKind;

export type OperationRequest =
  | { kind: Kind['trustRuntime']; provider: TrustableProvider; target: string }
  | { kind: Kind['untrustRuntime']; runtime_id: string }
  | { kind: Kind['connectProfile']; profile_id: string; runtime_id: string; stage_id?: string }
  | { kind: Kind['connectMonitoredRoute']; profile_id: string; runtime_id: string }
  | { kind: Kind['reconnectProfile']; profile_id: string }
  | { kind: Kind['disconnectProfile']; profile_id: string }
  | { kind: Kind['unbindProfile']; profile_id: string }
  | { kind: Kind['startEndpoint']; endpoint_id: string }
  | { kind: Kind['stopEndpoint']; endpoint_id: string }
  | { kind: Kind['deleteProfile']; profile_id: string }
  | { kind: Kind['rotateCredentials']; endpoint_id: string }
  | { kind: Kind['startProfileEndpoints']; profile_id: string }
  | { kind: Kind['stopProfileEndpoints']; profile_id: string }
  | { kind: Kind['checkConnection']; endpoint_id: string; check_url: string };

export const endpointKinds: readonly OperationKind[] = [
  operationKind.startEndpoint,
  operationKind.stopEndpoint,
  operationKind.rotateCredentials,
  operationKind.startProfileEndpoints,
  operationKind.stopProfileEndpoints,
  operationKind.checkConnection
];

// Kinds the controller runs on its own: they lock no change the user makes.
export const controllerKinds: readonly OperationKind[] = [operationKind.recoverProfile];

export const runtimeKinds: readonly OperationKind[] = [
  operationKind.trustRuntime,
  operationKind.untrustRuntime
];

export const isActive = (op: Operation) =>
  op.status === operationStatus.queued || op.status === operationStatus.running;

export const isUnfinished = (op: Operation) =>
  op.status === operationStatus.uncertain || op.status === operationStatus.interrupted;
