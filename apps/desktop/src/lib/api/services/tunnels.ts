import { endpoints } from '../endpoints';
import { request } from '../request';
import { decodeManagedTunnels } from '../schemas/tunnels';

export const getManagedTunnels = () => request(endpoints.managedTunnels, decodeManagedTunnels);
