import type { Listing } from '$lib/types/listing';
import { array, object, optional, string, timestamp, type Decoder } from '../decode';

export const listing = <T>(item: Decoder<T>) =>
  object<Listing<T>>({
    observed_at: optional(timestamp),
    items: array(item),
    error_code: optional(string)
  });
