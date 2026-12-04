import { httpMethod } from '../transport/types';
import type { RecoveryPolicy } from '$lib/types/recovery-policies';
import { endpoints } from '../endpoints';
import { request } from '../request';
import { decodeRecoveryPolicies, decodeRecoveryPolicy } from '../schemas/recovery-policies';

export const getRecoveryPolicies = async () =>
  (await request(endpoints.recoveryPolicies, decodeRecoveryPolicies)).items;

export const setRecoveryPolicy = (profileId: string, body: RecoveryPolicy) =>
  request(endpoints.profileRecovery(profileId), decodeRecoveryPolicy, {
    method: httpMethod.put,
    body
  });
