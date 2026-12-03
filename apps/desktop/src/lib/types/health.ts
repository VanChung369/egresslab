export type Health = {
  status: string;
  version: string;
  platform: string;
  uptime_seconds: number;
  mode: string;
  capabilities: Record<string, boolean>;
};
