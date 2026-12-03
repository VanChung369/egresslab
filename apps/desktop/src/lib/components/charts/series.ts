export type ChartSeries = 'download' | 'upload' | 'accent' | 'success' | 'warning' | 'critical';

export const seriesColor: Record<ChartSeries, string> = {
  download: 'var(--color-chart-download)',
  upload: 'var(--color-chart-upload)',
  accent: 'var(--color-accent)',
  success: 'var(--color-success)',
  warning: 'var(--color-warning)',
  critical: 'var(--color-critical)'
};
