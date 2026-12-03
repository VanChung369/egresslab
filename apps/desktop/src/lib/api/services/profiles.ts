import { endpoints } from '../endpoints';
import { listAll } from '../pagination';
import { request } from '../request';
import { decodeRoutingProfile } from '../schemas/profile';

export const getProfiles = () => listAll(endpoints.profiles, decodeRoutingProfile);

export const createProfile = (name: string) =>
  request(endpoints.profiles, decodeRoutingProfile, { method: 'POST', body: { name } });

export const renameProfile = (id: string, name: string) =>
  request(endpoints.profile(id), decodeRoutingProfile, { method: 'PATCH', body: { name } });
