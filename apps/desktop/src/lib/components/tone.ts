import type { IconName } from '$lib/components/icons';

export type Tone = 'success' | 'warning' | 'critical' | 'info' | 'accent' | 'neutral';

export const toneIcon: Record<Tone, IconName> = {
  success: 'check-circle',
  warning: 'alert-triangle',
  critical: 'x-circle',
  info: 'info',
  accent: 'info',
  neutral: 'dashed-circle'
};
