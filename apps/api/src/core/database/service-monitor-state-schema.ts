import type {
  MonitorStatus,
  MonitorEventKind,
} from '../../modules/service-logs/runtime-observation';
import type { NotificationLevel } from '../../modules/notifications/notification.types';

export interface ServiceMonitorStateSchema {
  service_runtime_discovery: {
    service_id: string;
    server_id: string;
    revision: number;
    attempts: number;
    next_at: number | null;
    suppressed: number;
  };
  service_monitor_observations: {
    location_id: string;
    status: MonitorStatus;
    checked_at: number | null;
    message: string;
    instances_json: string;
    config_key: string;
    next_at: number;
    lease: string | null;
    lease_until: number;
  };
  service_monitor_events: {
    id: string;
    location_id: string;
    kind: MonitorEventKind;
    status: MonitorStatus;
    level: NotificationLevel;
    message: string;
    created_at: number;
  };
  service_monitor_notices: {
    id: string;
    event_id: string;
    user_id: string;
    read_at: number | null;
  };
}
