import { httpMethod } from '../transport/types';
import type { OperationRequest } from '$lib/types/operations';
import type { RouteStageRole } from '$lib/types/profile';
import { endpoints } from '../endpoints';
import { request, requestOptional } from '../request';
import { decodeOperation, decodeOperations } from '../schemas/operations';
import { importConfigFile, stageNativeWireGuardConfig } from '../transport/native';

export const getOperations = async () =>
  (await request(endpoints.operations, decodeOperations)).items;

export const getOperation = (id: string) => request(endpoints.operation(id), decodeOperation);

export const submitOperation = (body: OperationRequest) =>
  request(endpoints.operations, decodeOperation, { method: httpMethod.post, body });

export const importWireGuardConfig = (
  profileId: string,
  runtimeId: string,
  stageRole?: RouteStageRole
) => requestOptional(() => importConfigFile(profileId, runtimeId, stageRole), decodeOperation);

export const stageWireGuardConfig = (
  profileId: string,
  runtimeId: string,
  stageRole?: RouteStageRole
) =>
  requestOptional(
    () => stageNativeWireGuardConfig(profileId, runtimeId, stageRole),
    decodeOperation
  );
