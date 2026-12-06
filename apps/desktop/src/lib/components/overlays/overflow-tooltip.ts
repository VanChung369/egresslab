export type OverflowTooltipMatch = {
  element: HTMLElement;
  text: string;
  mono: boolean;
};

export type TooltipPosition = {
  left: number;
  top: number;
  placement: 'top' | 'bottom';
};

const SKIP_TAGS = new Set(['INPUT', 'TEXTAREA', 'SELECT', 'SVG', 'PATH', 'OPTION']);
const MAX_ANCESTOR_DEPTH = 6;
const VIEWPORT_MARGIN = 12;
const GAP = 8;

function isMonoElement(element: HTMLElement, style: CSSStyleDeclaration): boolean {
  return (
    style.fontFamily.toLowerCase().includes('mono') ||
    element.classList.contains('text-code') ||
    element.classList.contains('text-code-small') ||
    element.classList.contains('code')
  );
}

/**
 * Detects whether an event target (or a close ancestor) has truncated text, either from CSS
 * `text-overflow: ellipsis` overflow or a shortened display string ending with `…` / `...` whose
 * full value is stored in `data-full-text` or `title`.
 */
export function findOverflowTooltip(
  start: EventTarget | null,
  stashedTitles: WeakMap<HTMLElement, string>
): OverflowTooltipMatch | null {
  if (!(start instanceof Element)) return null;
  if (SKIP_TAGS.has(start.tagName.toUpperCase())) return null;

  let current: HTMLElement | null =
    start instanceof HTMLElement ? start : start.closest<HTMLElement>('*');

  for (let depth = 0; depth < MAX_ANCESTOR_DEPTH && current; depth++) {
    if (current === document.body || current === document.documentElement) break;

    const style = getComputedStyle(current);
    const mono = isMonoElement(current, style);
    const stashed = stashedTitles.get(current);
    const nativeTitle = stashed ?? current.getAttribute('title');
    const explicitFull = current.dataset.fullText?.trim();
    const visibleText = (current.textContent ?? '').trim();

    const cssTruncated =
      (style.textOverflow === 'ellipsis' || current.classList.contains('text-truncate')) &&
      (current.scrollWidth > current.clientWidth + 1 ||
        current.scrollHeight > current.clientHeight + 1);

    if (cssTruncated && visibleText) {
      const full =
        explicitFull ||
        (nativeTitle && nativeTitle.length >= visibleText.length ? nativeTitle : visibleText);
      return { element: current, text: full, mono };
    }

    if (visibleText.endsWith('…') || visibleText.endsWith('...')) {
      const candidate = (explicitFull || nativeTitle || '').trim();
      if (candidate.length > visibleText.length) {
        return { element: current, text: candidate, mono };
      }
    }

    current = current.parentElement;
  }

  return null;
}

/**
 * Computes fixed viewport coordinates above (or flipped below) the target element, clamped inside
 * the viewport bounds.
 */
export function computeTooltipPosition(
  target: Pick<DOMRect, 'left' | 'top' | 'right' | 'bottom' | 'width'>,
  tip: { width: number; height: number },
  viewport: { width: number; height: number }
): TooltipPosition {
  const maxLeft = Math.max(VIEWPORT_MARGIN, viewport.width - tip.width - VIEWPORT_MARGIN);
  const centered = target.left + target.width / 2 - tip.width / 2;
  const left = Math.round(Math.min(Math.max(centered, VIEWPORT_MARGIN), maxLeft));

  const fitsAbove = target.top - tip.height - GAP >= VIEWPORT_MARGIN;
  if (fitsAbove) {
    return {
      left,
      top: Math.round(target.top - tip.height - GAP),
      placement: 'top'
    };
  }

  const maxTop = Math.max(VIEWPORT_MARGIN, viewport.height - tip.height - VIEWPORT_MARGIN);
  return {
    left,
    top: Math.round(Math.min(target.bottom + GAP, maxTop)),
    placement: 'bottom'
  };
}
