type Layer = { close: () => void };

const stack: Layer[] = [];
let listening = false;

function onKeydown(event: KeyboardEvent): void {
  if (event.key !== 'Escape' || stack.length === 0) return;
  event.preventDefault();
  stack[stack.length - 1].close();
}

export const layerOpen = () => stack.length > 0;

export function pushLayer(close: () => void): () => void {
  const layer = { close };
  stack.push(layer);
  if (!listening) {
    window.addEventListener('keydown', onKeydown);
    listening = true;
  }
  return () => {
    const index = stack.indexOf(layer);
    if (index >= 0) stack.splice(index, 1);
  };
}

const focusableSelector = [
  'a[href]',
  'button:not([disabled])',
  'input:not([disabled])',
  'select:not([disabled])',
  'textarea:not([disabled])',
  '[tabindex]'
]
  .map((selector) => `${selector}:not([tabindex="-1"])`)
  .join(', ');

export function focusableIn(container: HTMLElement): HTMLElement[] {
  return [...container.querySelectorAll<HTMLElement>(focusableSelector)];
}

export function trapFocus(event: KeyboardEvent, container: HTMLElement): void {
  if (event.key !== 'Tab') return;
  const items = focusableIn(container);
  if (items.length === 0) {
    event.preventDefault();
    return;
  }
  // Wherever focus sits, an element out of the tab order included: when no item lies ahead in
  // the direction of travel, the browser would leave the dialog, so it wraps instead.
  const active = document.activeElement;
  const ahead = event.shiftKey
    ? Node.DOCUMENT_POSITION_PRECEDING
    : Node.DOCUMENT_POSITION_FOLLOWING;
  if (active && items.some((item) => (active.compareDocumentPosition(item) & ahead) !== 0)) return;
  event.preventDefault();
  (event.shiftKey ? items[items.length - 1] : items[0]).focus();
}

const staysActiveAttribute = 'data-stays-active';

export const staysActive = { [staysActiveAttribute]: '' };

function keepsActive(element: Element): boolean {
  return (
    element.hasAttribute(staysActiveAttribute) ||
    !!element.querySelector(`[${staysActiveAttribute}]`)
  );
}

const modalStack: Element[] = [];
let inertSiblings: HTMLElement[] = [];

function refreshInertSiblings(): void {
  for (const sibling of inertSiblings) sibling.inert = false;
  inertSiblings = [];

  const element = modalStack.at(-1);
  if (!element) return;
  for (
    let node = element;
    node.parentElement && node !== document.body;
    node = node.parentElement
  ) {
    for (const sibling of node.parentElement.children) {
      if (sibling === node || !(sibling instanceof HTMLElement) || keepsActive(sibling)) continue;
      if (sibling.inert) continue;
      sibling.inert = true;
      inertSiblings.push(sibling);
    }
  }
}

export function inertOutside(element: Element): () => void {
  modalStack.push(element);
  refreshInertSiblings();
  return () => {
    const index = modalStack.lastIndexOf(element);
    if (index < 0) return;
    const wasTop = index === modalStack.length - 1;
    modalStack.splice(index, 1);
    if (wasTop) refreshInertSiblings();
  };
}

// A dialog shown with show() as a modal: the rest of the app is inert, Tab stays inside, Escape and
// a click on the backdrop close it, and focus goes back where it was.
export function showModal(
  backdrop: HTMLElement,
  panel: HTMLDialogElement,
  close: () => void,
  initial: HTMLElement
): () => void {
  const previous = document.activeElement as HTMLElement | null;
  const releaseLayer = pushLayer(close);
  const onBackdropClick = (event: MouseEvent) => {
    if (event.target === backdrop) close();
  };
  const onKeydown = (event: KeyboardEvent) => trapFocus(event, panel);
  backdrop.addEventListener('click', onBackdropClick);
  panel.addEventListener('keydown', onKeydown);
  const restoreOutside = inertOutside(backdrop);
  panel.show();
  initial.focus();
  return () => {
    panel.close();
    restoreOutside();
    releaseLayer();
    backdrop.removeEventListener('click', onBackdropClick);
    panel.removeEventListener('keydown', onKeydown);
    queueMicrotask(() => {
      if (!previous?.isConnected || previous.closest('[inert]')) return;
      const activeModal = [...document.querySelectorAll('dialog[open][aria-modal="true"]')]
        .filter((candidate) => !candidate.closest('[inert]'))
        .at(-1);
      if (!activeModal || activeModal.contains(previous)) previous.focus();
    });
  };
}
