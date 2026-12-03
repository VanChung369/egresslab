import { endpoints } from '../endpoints';
import { request } from '../request';
import { decodeLeaseStatuses, decodeReservations } from '../schemas/reservations';

export const getReservations = () => request(endpoints.reservations, decodeReservations);

export const getLeaseStatus = () => request(endpoints.leaseStatus, decodeLeaseStatuses);
