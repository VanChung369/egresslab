import { endpoints } from '../endpoints';
import { request } from '../request';
import { decodeDashboard } from '../schemas/dashboard';

export const getDashboard = () => request(endpoints.dashboard, decodeDashboard);
