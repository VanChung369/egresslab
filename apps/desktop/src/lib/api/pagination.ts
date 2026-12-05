import { apiConfig } from './config';
import { array, integer, object, optional, type Decoder } from './decode';
import { withQuery } from './endpoints';
import { inTurn } from './queue';
import { request } from './request';

export type Page<T> = { items: T[]; next_offset?: number };

export const decodePage = <T>(decodeItem: Decoder<T>) =>
  object<Page<T>>({ items: array(decodeItem), next_offset: optional(integer) });

export function listAll<T>(path: string, decodeItem: Decoder<T>): Promise<T[]> {
  const page = decodePage(decodeItem);

  return inTurn(async () => {
    const items: T[] = [];
    let offset = 0;

    for (;;) {
      const read = await request(withQuery(path, { limit: apiConfig.pageSize, offset }), page);
      items.push(...read.items);

      if (read.next_offset === undefined || read.next_offset <= offset) return items;
      offset = read.next_offset;
    }
  });
}
