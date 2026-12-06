export const densities = ['comfortable', 'compact'] as const;
export type Density = (typeof densities)[number];

export const uiScales = ['90', '100', '110', '125'] as const;
export type UiScale = (typeof uiScales)[number];

type Preferences = {
  density: Density;
  uiScale: UiScale;
  motion: boolean;
};

const storageKey = 'egresslab.prefs';

const defaults: Preferences = {
  density: 'comfortable',
  uiScale: '100',
  motion: true
};

function isDensity(value: unknown): value is Density {
  return densities.some((item) => item === value);
}

function isUiScale(value: unknown): value is UiScale {
  return uiScales.some((item) => item === value);
}

function load(): Preferences {
  if (typeof window === 'undefined') return { ...defaults };
  try {
    const raw = window.localStorage.getItem(storageKey);
    if (!raw) return { ...defaults };
    const parsed = JSON.parse(raw) as Partial<Preferences>;
    return {
      density: isDensity(parsed.density) ? parsed.density : defaults.density,
      uiScale: isUiScale(parsed.uiScale) ? parsed.uiScale : defaults.uiScale,
      motion: typeof parsed.motion === 'boolean' ? parsed.motion : defaults.motion
    };
  } catch {
    return { ...defaults };
  }
}

const current = $state<Preferences>(load());

function apply(prefs: Preferences): void {
  if (typeof document === 'undefined') return;
  const root = document.documentElement;
  root.dataset.density = prefs.density;
  root.dataset.motion = prefs.motion ? 'normal' : 'calm';
  root.style.setProperty('--ui-scale', String(Number(prefs.uiScale) / 100));
}

function persist(): void {
  apply(current);
  if (typeof window === 'undefined') return;
  try {
    window.localStorage.setItem(storageKey, JSON.stringify(current));
  } catch {
    return;
  }
}

if (typeof document !== 'undefined') apply(current);

export function preferences(): Preferences {
  return current;
}

export function setDensity(density: Density): void {
  current.density = density;
  persist();
}

export function setUiScale(uiScale: UiScale): void {
  current.uiScale = uiScale;
  persist();
}

export function setMotion(motion: boolean): void {
  current.motion = motion;
  persist();
}
