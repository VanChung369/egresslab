import { describe, expect, it } from 'vitest';
import { copyText } from './clipboard';

function fakeBoard(expireRefused = false) {
  const board = {
    text: '',
    expiring: [] as string[],
    write: async (value: string) => {
      board.text = value;
    },
    expire: async (value: string) => {
      board.expiring.push(value);
      if (expireRefused) throw new Error('WINDOW_NOT_AUTHORIZED');
    }
  };
  return board;
}

describe('copied text', () => {
  it('hands a secret to the app process to expire', async () => {
    const board = fakeBoard();
    await copyText('s3cret', true, board.write, board.expire);
    expect(board.text).toBe('s3cret');
    expect(board.expiring).toEqual(['s3cret']);
  });

  it('does not expire text that is not secret', async () => {
    const board = fakeBoard();
    await copyText('127.0.0.1:1080', false, board.write, board.expire);
    expect(board.text).toBe('127.0.0.1:1080');
    expect(board.expiring).toEqual([]);
  });

  it('a refused expiry is not reported as a failed copy', async () => {
    const board = fakeBoard(true);
    await expect(copyText('s3cret', true, board.write, board.expire)).resolves.toBeUndefined();
    expect(board.expiring).toEqual(['s3cret']);
  });

  it('a refused write is reported and expires nothing', async () => {
    const board = fakeBoard();
    const refused = async () => {
      throw new Error('NotAllowedError');
    };
    await expect(copyText('s3cret', true, refused, board.expire)).rejects.toThrow();
    expect(board.expiring).toEqual([]);
  });
});
