import type { RuntimeConfig } from '$lib/types/runtime-config';
import { endpoints } from '../endpoints';
import { request } from '../request';

export const getRuntimeConfig = () => request<RuntimeConfig>(endpoints.runtimeConfig);
