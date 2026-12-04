import { endpoints } from '../endpoints';
import { request } from '../request';
import { decodeRouteView } from '../schemas/routes';

export const getRoutes = () => request(endpoints.routes, decodeRouteView);
