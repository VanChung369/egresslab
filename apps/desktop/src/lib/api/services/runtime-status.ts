import { endpoints } from '../endpoints';
import { request } from '../request';
import { decodeRuntimeStatus } from '../schemas/runtime-status';

export const getRuntimeStatus = () => request(endpoints.runtimeStatus, decodeRuntimeStatus);
