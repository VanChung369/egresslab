import { endpoints } from '../endpoints';
import { request } from '../request';
import { decodeRuntimeConfig } from '../schemas/runtime-config';

export const getRuntimeConfig = () => request(endpoints.runtimeConfig, decodeRuntimeConfig);
