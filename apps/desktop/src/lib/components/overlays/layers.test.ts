import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { trapFocus } from './layers';

const following = 4;
const preceding = 2;

// Elements in document order; tabbable ones are what the container's query returns.
function dialog(names: string[], tabbable: string[]) {
  const focused: string[] = [];
  const elements = names.map((name, order) => ({
    name,
    order,
    focus: () => {
      focused.push(name);
      page.activeElement = element(name);
    },
    compareDocumentPosition: (other: { order: number }) =>
      other.order === order ? 0 : other.order > order ? following : preceding
  }));
  const element = (name: string) => elements.find((item) => item.name === name)!;
  const page = { activeElement: elements[0] as unknown };
  const container = {
    querySelectorAll: () => tabbable.map(element)
  } as unknown as HTMLElement;
  vi.stubGlobal('document', page);
  return { container, focused, focus: (name: string) => (page.activeElement = element(name)) };
}

function tab(container: HTMLElement, shiftKey = false) {
  const event = { key: 'Tab', shiftKey, defaultPrevented: false, preventDefault: vi.fn() };
  trapFocus(event as unknown as KeyboardEvent, container);
  return event.preventDefault.mock.calls.length > 0;
}

describe('trapFocus', () => {
  beforeEach(() => {
    vi.stubGlobal('Node', {
      DOCUMENT_POSITION_FOLLOWING: following,
      DOCUMENT_POSITION_PRECEDING: preceding
    });
  });

  afterEach(() => {
    vi.unstubAllGlobals();
  });

  it('wraps from the last item to the first and back', () => {
    const { container, focused, focus } = dialog(['input', 'close'], ['input', 'close']);
    focus('close');
    expect(tab(container)).toBe(true);
    expect(focused).toEqual(['input']);
    expect(tab(container, true)).toBe(true);
    expect(focused).toEqual(['input', 'close']);
  });

  it('leaves a move inside the dialog to the browser', () => {
    const { container, focus } = dialog(['input', 'close'], ['input', 'close']);
    focus('input');
    expect(tab(container)).toBe(false);
  });

  it('wraps from an option that is not in the tab order', () => {
    const { container, focused, focus } = dialog(['input', 'option'], ['input']);
    focus('option');
    expect(tab(container)).toBe(true);
    expect(focused).toEqual(['input']);
  });

  it('wraps backwards from the dialog body before its first item', () => {
    const { container, focused, focus } = dialog(['main', 'name', 'save'], ['name', 'save']);
    focus('main');
    expect(tab(container, true)).toBe(true);
    expect(focused).toEqual(['save']);
    focus('main');
    expect(tab(container)).toBe(false);
  });
});
