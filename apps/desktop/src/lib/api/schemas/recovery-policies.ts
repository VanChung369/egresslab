import type { RecoveryPolicyView } from '$lib/types/recovery-policies';
import { array, boolean, integer, object, string } from '../decode';

export const decodeRecoveryPolicy = object<RecoveryPolicyView>({
  profile_id: string,
  enabled: boolean,
  same_ip: boolean,
  max_attempts: integer
});

export const decodeRecoveryPolicies = object<{ items: RecoveryPolicyView[] }>({
  items: array(decodeRecoveryPolicy)
});
