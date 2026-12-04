import { endpoints } from '../endpoints';
import { request } from '../request';
import { decodeIPStatusView } from '../schemas/ip-status';

export const getIPStatus = () => request(endpoints.ipStatus, decodeIPStatusView);
