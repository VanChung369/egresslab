import { eventLevels, type ControllerEvent, type EventsView } from '$lib/types/events';
import { array, boolean, integer, object, oneOf, optional, string, timestamp } from '../decode';

export const decodeEvent = object<ControllerEvent>({
  id: string,
  timestamp: timestamp,
  level: oneOf(eventLevels),
  code: string,
  profile_id: optional(string),
  runtime_id: optional(string),
  endpoint_id: optional(string),
  operation_id: optional(string),
  reservation_id: optional(string),
  error_code: optional(string)
});

export const decodeEvents = object<EventsView>({
  boot_id: string,
  last_id: integer,
  truncated: boolean,
  items: array(decodeEvent)
});
