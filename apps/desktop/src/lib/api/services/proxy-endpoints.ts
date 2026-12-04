import { httpMethod } from '../transport/types';
import type { NewProxyEndpoint } from '$lib/types/proxy-endpoints';
import { noContent } from '../decode';
import { endpoints } from '../endpoints';
import { request } from '../request';
import {
  decodeEndpointCredentials,
  decodeEndpointView,
  decodeProxyEndpoint
} from '../schemas/proxy-endpoints';

export const getEndpointStatus = () => request(endpoints.endpointStatus, decodeEndpointView);

export const createProxyEndpoint = (body: NewProxyEndpoint) =>
  request(endpoints.proxyEndpoints, decodeProxyEndpoint, { method: httpMethod.post, body });

export const deleteProxyEndpoint = (id: string) =>
  request(endpoints.proxyEndpoint(id), noContent, { method: httpMethod.delete });

export const getEndpointCredentials = (id: string) =>
  request(endpoints.proxyEndpointCredentials(id), decodeEndpointCredentials);
