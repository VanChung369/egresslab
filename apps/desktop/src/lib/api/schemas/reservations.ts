import type { LeaseStatus, ReservedIP } from '$lib/types/reservations';
import { boolean, object, optional, string, timestamp } from '../decode';
import { listing } from './listing';

const decodeReservedIP = object<ReservedIP>({
  id: string,
  profile_id: string,
  runtime_id: string,
  namespace: string,
  generation: string,
  egress_ipv4: string,
  reserved_at: timestamp
});

const decodeLeaseStatus = object<LeaseStatus>({
  profile_id: string,
  reservation_id: string,
  prepared: boolean,
  monitor_healthy: boolean,
  error_code: optional(string)
});

export const decodeReservations = listing(decodeReservedIP);
export const decodeLeaseStatuses = listing(decodeLeaseStatus);
