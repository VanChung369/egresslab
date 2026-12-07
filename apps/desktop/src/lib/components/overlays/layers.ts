type Layer = { close: () => void };

const stack: Layer[] = [];
let listening = false;

function onKeydown(event: KeyboardEvent): void {
  if (event.key !== 'Escape' || stack.length === 0) return;
  event.preventDefault();
  stack[stack.length - 1].close();
}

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

const focusableSelector =
  'a[href], button:not([disabled]), input:not([disabled]), select:not([disabled]), textarea:not([disabled]), [tabindex]:not([tabindex="-1"])';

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
  const first = items[0];
  const last = items[items.length - 1];
  if (event.shiftKey && document.activeElement === first) {
    event.preventDefault();
    last.focus();
  } else if (!event.shiftKey && document.activeElement === last) {
    event.preventDefault();
    first.focus();
  }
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
