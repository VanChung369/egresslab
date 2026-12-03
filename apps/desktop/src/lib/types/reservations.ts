export type ReservedIP = {
  id: string;
  profile_id: string;
  runtime_id: string;
  namespace: string;
  generation: string;
  egress_ipv4: string;
  reserved_at: string;
};

export type LeaseStatus = {
  profile_id: string;
  reservation_id: string;
  prepared: boolean;
  monitor_healthy: boolean;
  error_code?: string;
};
