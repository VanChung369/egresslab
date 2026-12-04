export const lifecycleState = {
  done: 'done',
  current: 'current',
  failed: 'failed',
  pending: 'pending'
} as const;

export type LifecycleState = (typeof lifecycleState)[keyof typeof lifecycleState];
