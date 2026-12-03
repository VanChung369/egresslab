import { apiConfig } from './config';
import { array, integer, object, optional, type Decoder } from './decode';
import { withQuery } from './endpoints';
import { inTurn } from './queue';
import { request } from './request';

type Page<T> = { items: T[]; next_offset?: number };

export function listAll<T>(path: string, decodeItem: Decoder<T>): Promise<T[]> {
  const decodePage = object<Page<T>>({ items: array(decodeItem), next_offset: optional(integer) });

  return inTurn(async () => {
    const items: T[] = [];
    let offset = 0;

    for (;;) {
      const page = await request(
        withQuery(path, { limit: apiConfig.pageSize, offset }),
        decodePage
      );
      items.push(...page.items);

      if (page.next_offset === undefined || page.next_offset <= offset) return items;
      offset = page.next_offset;
    }
  });
}
