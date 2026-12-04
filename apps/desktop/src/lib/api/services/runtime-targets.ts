import { endpoints } from '../endpoints';
import { request } from '../request';
import { decodeRuntimeTargets } from '../schemas/runtime-targets';

export const getRuntimeTargets = () => request(endpoints.runtimeTargets, decodeRuntimeTargets);
