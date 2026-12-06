import type { RouteDefinition } from '$lib/types/profile';
import { httpMethod } from '../transport/types';
import { endpoints } from '../endpoints';
import { listAll } from '../pagination';
import { request } from '../request';
import { decodeRoutingProfile } from '../schemas/profile';

export const getProfiles = () => listAll(endpoints.profiles, decodeRoutingProfile);

type ProfileSettings = {
  name: string;
  route?: RouteDefinition;
  preferred_runtime_id?: string;
};

export const createProfile = (body: ProfileSettings) =>
  request(endpoints.profiles, decodeRoutingProfile, {
    method: httpMethod.post,
    body
  });

export const updateProfile = (id: string, body: ProfileSettings) =>
  request(endpoints.profile(id), decodeRoutingProfile, {
    method: httpMethod.patch,
    body
  });
