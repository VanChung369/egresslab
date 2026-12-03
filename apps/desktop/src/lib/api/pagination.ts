import { apiConfig } from './config';
import { withQuery } from './endpoints';
import { inTurn } from './queue';
import { request } from './request';

type Page<T> = { items: T[]; next_offset?: number };

export function listAll<T>(path: string): Promise<T[]> {
  return inTurn(async () => {
    const items: T[] = [];
    let offset = 0;

    for (;;) {
      const page = await request<Page<T>>(withQuery(path, { limit: apiConfig.pageSize, offset }));
      items.push(...page.items);

      if (page.next_offset === undefined || page.next_offset <= offset) return items;
      offset = page.next_offset;
    }
  });
}
