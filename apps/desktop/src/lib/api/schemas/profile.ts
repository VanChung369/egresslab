import type { RoutingProfile } from '$lib/types/profile';
import { boolean, object, optional, string, timestamp } from '../decode';

export const decodeRoutingProfile = object<RoutingProfile>({
  id: string,
  name: string,
  status: string,
  unique_ip_required: boolean,
  kill_switch_required: boolean,
  tunnel_id: optional(string),
  created_at: timestamp
});
