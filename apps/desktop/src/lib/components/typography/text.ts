export const textVariants = [
  'page-title',
  'section-title',
  'card-title',
  'body',
  'default',
  'label',
  'caption',
  'overline',
  'metric',
  'code',
  'code-small'
] as const;

export type TextVariant = (typeof textVariants)[number];

export const textTones = [
  'default',
  'secondary',
  'muted',
  'success',
  'warning',
  'critical',
  'info',
  'accent'
] as const;

export type TextTone = (typeof textTones)[number];

export const defaultTextElement: Record<TextVariant, string> = {
  'page-title': 'h1',
  'section-title': 'h2',
  'card-title': 'h3',
  body: 'p',
  default: 'span',
  label: 'span',
  caption: 'span',
  overline: 'span',
  metric: 'span',
  code: 'code',
  'code-small': 'code'
};
