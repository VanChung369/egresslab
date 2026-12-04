import { endpoints, withQuery } from '../endpoints';
import { request } from '../request';
import { decodeEvents } from '../schemas/events';

export const getEvents = (after: number) =>
  request(withQuery(endpoints.events, { after }), decodeEvents);
