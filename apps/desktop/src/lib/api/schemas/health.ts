import type { Health } from '$lib/types/health';
import { boolean, integer, object, record, string } from '../decode';

export const decodeHealth = object<Health>({
  status: string,
  version: string,
  platform: string,
  uptime_seconds: integer,
  mode: string,
  capabilities: record(boolean)
});
