// The controller's rule for a profile's or an endpoint's name, after trimming.
export const nameLengthRange = { min: 2, max: 64 } as const;

export type RoutingProfile = {
  id: string;
  name: string;
  status: string;
  unique_ip_required: boolean;
  kill_switch_required: boolean;
  tunnel_id?: string;
  created_at: string;
};
