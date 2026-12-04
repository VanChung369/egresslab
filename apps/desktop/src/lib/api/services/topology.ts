import { endpoints } from '../endpoints';
import { request } from '../request';
import { decodeTopology } from '../schemas/topology';

export const getTopology = () => request(endpoints.topology, decodeTopology);
