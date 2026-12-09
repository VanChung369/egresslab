import { describe, expect, it } from 'vitest';
import { ApiError, clientErrorCodes } from '$lib/api/errors';
import { copyText } from './clipboard';

function fakeBoard() {
  const board = {
    text: '',
    secrets: [] as string[],
    write: async (value: string) => {
      board.text = value;
    },
    writeSecret: async (value: string) => {
      board.secrets.push(value);
      board.text = value;
    }
  };
  return board;
}

const refused = async () => {
  throw new Error('CLIPBOARD_UNAVAILABLE');
};

describe('copied text', () => {
  it('a secret is written by the app process, which expires it', async () => {
    const board = fakeBoard();
    await copyText('s3cret', true, board.write, board.writeSecret);
    expect(board.secrets).toEqual(['s3cret']);
    expect(board.text).toBe('s3cret');
  });

  it('other text is written by the webview', async () => {
    const board = fakeBoard();
    await copyText('127.0.0.1:1080', false, board.write, board.writeSecret);
    expect(board.secrets).toEqual([]);
    expect(board.text).toBe('127.0.0.1:1080');
  });

  it('outside the desktop app a secret is written by the webview', async () => {
    const board = fakeBoard();
    const noApp = async () => {
      throw new ApiError(clientErrorCodes.desktopRequired, '', 0);
    };
    await copyText('s3cret', true, board.write, noApp);
    expect(board.text).toBe('s3cret');
  });

  it('a secret the app refused is not written by the webview', async () => {
    const board = fakeBoard();
    const unavailable = async () => {
      throw new ApiError(clientErrorCodes.desktopUnavailable, '', 0, 'CLIPBOARD_UNAVAILABLE');
    };
    await expect(copyText('s3cret', true, board.write, unavailable)).rejects.toThrow();
    expect(board.text).toBe('');
  });

  it('a refused write is reported, for a secret too', async () => {
    const board = fakeBoard();
    await expect(copyText('s3cret', true, board.write, refused)).rejects.toThrow();
    await expect(copyText('127.0.0.1:1080', false, refused, board.writeSecret)).rejects.toThrow();
    expect(board.text).toBe('');
  });
});
