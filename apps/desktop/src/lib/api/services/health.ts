import { endpoints } from '../endpoints';
import { request } from '../request';
import { decodeHealth } from '../schemas/health';

export const getHealth = () => request(endpoints.health, decodeHealth);
