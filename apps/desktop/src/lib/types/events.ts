export const eventLevel = {
  info: 'info',
  warning: 'warning',
  error: 'error'
} as const;

export const eventLevels = Object.values(eventLevel);

export type EventLevel = (typeof eventLevels)[number];

// What the controller saw or did, naming resources by ID only. Codes are a closed set:
// "operation.<kind>.<status>", "runtime.<status>", "route.<state>" and the fixed ones.
export type ControllerEvent = {
  id: string;
  timestamp: string;
  level: EventLevel;
  code: string;
  profile_id?: string;
  runtime_id?: string;
  endpoint_id?: string;
  operation_id?: string;
  reservation_id?: string;
  error_code?: string;
};

// Truncated: events after the asked one were dropped from the controller's ring before this read.
export type EventsView = {
  boot_id: string;
  last_id: number;
  truncated: boolean;
  items: ControllerEvent[];
};
