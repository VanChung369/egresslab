import { operationKinds, operationStatuses, type Operation } from '$lib/types/operations';
import { array, object, oneOf, optional, string, timestamp } from '../decode';

export const decodeOperation = object<Operation>({
  id: string,
  kind: oneOf(operationKinds),
  status: oneOf(operationStatuses),
  profile_id: optional(string),
  runtime_id: optional(string),
  stage_id: optional(string),
  endpoint_id: optional(string),
  egress_ip: optional(string),
  step: string,
  error_code: optional(string),
  created_at: timestamp,
  started_at: optional(timestamp),
  completed_at: optional(timestamp)
});

export const decodeOperations = object<{ items: Operation[] }>({ items: array(decodeOperation) });
