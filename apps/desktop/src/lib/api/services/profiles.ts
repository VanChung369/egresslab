import { endpoints } from '../endpoints';
import { listAll } from '../pagination';
import { decodeRoutingProfile } from '../schemas/profile';

export const getProfiles = () => listAll(endpoints.profiles, decodeRoutingProfile);
