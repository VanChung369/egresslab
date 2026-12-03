import type { Health } from '$lib/types/health';
import { endpoints } from '../endpoints';
import { request } from '../request';

export const getHealth = () => request<Health>(endpoints.health);
