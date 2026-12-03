import type { RoutingProfile } from '$lib/types/profile';
import { endpoints } from '../endpoints';
import { listAll } from '../pagination';

export const getProfiles = () => listAll<RoutingProfile>(endpoints.profiles);
