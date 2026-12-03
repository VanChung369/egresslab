export const colorGroups = ['surface', 'text', 'status', 'chart'] as const;

export type ColorGroup = (typeof colorGroups)[number];

export type ColorToken = {
  name: string;
  group: ColorGroup;
  dark: string;
  light: string;
  contrastWith?: string;
};

const statusBase = /^--color-(accent|success|warning|critical|info)$/;

function themeRules(): { dark?: CSSStyleDeclaration; light?: CSSStyleDeclaration } {
  const found: { dark?: CSSStyleDeclaration; light?: CSSStyleDeclaration } = {};
  for (const sheet of Array.from(document.styleSheets)) {
    let rules: CSSRuleList;
    try {
      rules = sheet.cssRules;
    } catch {
      continue;
    }
    for (const rule of Array.from(rules)) {
      if (!(rule instanceof CSSStyleRule)) continue;
      const selector = rule.selectorText.replace(/"/g, "'");
      if (selector === ':root' && rule.style.getPropertyValue('--color-background'))
        found.dark = rule.style;
      if (selector === ":root[data-theme='light']") found.light = rule.style;
    }
  }
  return found;
}

function groupOf(name: string): ColorGroup {
  if (name.startsWith('--color-text') || name.startsWith('--color-on-')) return 'text';
  if (/^--color-(accent|success|warning|critical|info|neutral)/.test(name)) return 'status';
  if (name.startsWith('--color-chart-')) return 'chart';
  return 'surface';
}

function contrastBackground(name: string): string | undefined {
  if (name === '--color-on-accent') return '--color-accent';
  if (name.startsWith('--color-text') || statusBase.test(name)) return '--color-surface';
  return undefined;
}

export function readColorTokens(): ColorToken[] {
  const { dark, light } = themeRules();
  if (!dark) return [];
  const tokens: ColorToken[] = [];
  for (let index = 0; index < dark.length; index++) {
    const name = dark[index];
    if (!name.startsWith('--color-')) continue;
    const value = dark.getPropertyValue(name).trim();
    tokens.push({
      name,
      group: groupOf(name),
      dark: value,
      light: light?.getPropertyValue(name).trim() || value,
      contrastWith: contrastBackground(name)
    });
  }
  return tokens;
}

export function tokenValue(name: string): string {
  return getComputedStyle(document.documentElement).getPropertyValue(name).trim();
}

function channels(color: string): number[] | undefined {
  const hex = /^#([0-9a-f]{6})$/i.exec(color);
  if (hex) return [0, 2, 4].map((start) => parseInt(hex[1].slice(start, start + 2), 16));
  const rgb = /^rgba?\(([^)]+)\)$/.exec(color);
  if (!rgb) return undefined;
  const parts = rgb[1]
    .split(/[\s,/]+/)
    .filter(Boolean)
    .map(Number);
  if (parts.length === 4 && parts[3] < 1) return undefined;
  return parts.slice(0, 3);
}

function luminance(rgb: number[]): number {
  const [r, g, b] = rgb.map((channel) => {
    const value = channel / 255;
    return value <= 0.03928 ? value / 12.92 : ((value + 0.055) / 1.055) ** 2.4;
  });
  return 0.2126 * r + 0.7152 * g + 0.0722 * b;
}

export function contrast(foreground: string, background: string): string | undefined {
  const front = channels(foreground);
  const back = channels(background);
  if (!front || !back) return undefined;
  const [lighter, darker] = [luminance(front), luminance(back)].sort((a, b) => b - a);
  return `${((lighter + 0.05) / (darker + 0.05)).toFixed(1)}:1`;
}
