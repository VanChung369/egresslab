export type RecoveryPolicy = {
  enabled: boolean;
  same_ip: boolean;
  max_attempts: number;
};

export type RecoveryPolicyView = RecoveryPolicy & { profile_id: string };

export const recoveryAttemptRange = { min: 1, max: 20 } as const;

// The controller's policy for a profile with none saved.
export const defaultRecoveryPolicy: RecoveryPolicy = {
  enabled: false,
  same_ip: true,
  max_attempts: 3
};
