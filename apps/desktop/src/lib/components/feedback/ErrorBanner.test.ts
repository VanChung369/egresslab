import { describe, expect, it } from 'vitest';
import { render } from 'svelte/server';
import ErrorBanner from './ErrorBanner.svelte';
import { ApiError, clientErrorCodes, controllerErrorCodes } from '$lib/api/errors';
import { hasMessage, t, type MessageKey } from '$lib/i18n/index.svelte';

const untranslatedCode = 'HELPER_SAID_SOMETHING_NEW';

function paragraphs(error: ApiError): string[] {
  const { body } = render(ErrorBanner, { props: { error } });
  return [...body.matchAll(/<p\b[^>]*>([\s\S]*?)<\/p>/g)].map(([, text]) =>
    text
      .replace(/<!--[\s\S]*?-->/g, '')
      .replace(/&lt;/g, '<')
      .replace(/&amp;/g, '&')
      .trim()
  );
}

const translation = (code: string) => t(`errors.${code}` as MessageKey);

describe('ErrorBanner text', () => {
  it('shows the translation of a known code over the server message', () => {
    const code = controllerErrorCodes.operationActive;
    const [text] = paragraphs(new ApiError(code, 'the server words it differently', 409));

    expect(text).toBe(translation(code));
  });

  it('shows the server message for a code without a translation', () => {
    expect(hasMessage(`errors.${untranslatedCode}`)).toBe(false);

    const [text] = paragraphs(
      new ApiError(untranslatedCode, 'the helper refused the request', 409)
    );

    expect(text).toBe('the helper refused the request');
  });

  it('falls back to the unexpected-error text without a message', () => {
    const [text] = paragraphs(new ApiError(untranslatedCode, '', 0));

    expect(text).toBe(translation(clientErrorCodes.unknown));
  });

  it('shows the code itself untranslated, with the HTTP status when there is one', () => {
    const code = controllerErrorCodes.operationActive;

    expect(paragraphs(new ApiError(code, '', 409))[1]).toBe(`${code} · HTTP 409`);
    expect(paragraphs(new ApiError(code, '', 0))[1]).toBe(code);
  });
});
