import type { OperationRequest } from '$lib/types/operations';
import { endpoints } from '../endpoints';
import { request } from '../request';
import { decodeOperation, decodeOperations } from '../schemas/operations';

export const getOperations = async () =>
  (await request(endpoints.operations, decodeOperations)).items;

export const getOperation = (id: string) => request(endpoints.operation(id), decodeOperation);

export const submitOperation = (body: OperationRequest) =>
  request(endpoints.operations, decodeOperation, { method: 'POST', body });
