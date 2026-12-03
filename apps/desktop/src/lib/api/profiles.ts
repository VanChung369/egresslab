import { listAll } from './client';

export type RoutingProfile = {
  id: string;
  name: string;
  status: string;
  unique_ip_required: boolean;
  kill_switch_required: boolean;
  tunnel_id?: string;
  created_at: string;
};

export const getProfiles = () => listAll<RoutingProfile>('/profiles');
