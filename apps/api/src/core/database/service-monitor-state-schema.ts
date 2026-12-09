import type { ColumnType, Generated } from 'kysely';
import type {
  MonitorStatus,
  MonitorEventKind,
} from '../../modules/service-logs/runtime-observation';
import type { NotificationLevel } from '../../modules/notifications/notification.types';

import type { IncidentTables } from './incident-collaboration';
export interface ServiceMonitorStateSchema extends IncidentTables {
  maintenance_windows: {
    id: string;
    scope_type: 'SERVER' | 'GROUP';
    scope_id: string;
    scope_name: string;
    reason: string;
    starts_at: number;
    ends_at: number;
    ended_at: number | null;
    created_at: number;
  };
  maintenance_window_servers: {
    window_id: string;
    server_id: string;
    server_name: string;
  };
  service_monitor_host_outages: {
    server_id: string;
    event_id: string;
  };
  service_monitor_deferred: {
    location_id: string;
    event_id: string;
  };
  service_runtime_discovery: {
    last_error: string | null;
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
    instances_json: Generated<string>;
    id: string;
    location_id: string;
    host_recovered_at: ColumnType<number | null, number | null | undefined, number | null>;
    host_event_id: ColumnType<string | null, string | null | undefined, string | null>;
    kind: MonitorEventKind;
    status: MonitorStatus;
    level: NotificationLevel;
    message: string;
    created_at: number;
  };
  service_monitor_notices: {
    delivered_at: ColumnType<number | null, number | null | undefined, number | null>;
    id: string;
    event_id: string;
    user_id: string;
    read_at: number | null;
  };
  service_monitor_responses: {
    id: string;
    event_id: string;
    plan_id: string;
    task_id: string | null;
    run_id: string | null;
    created_at: number;
  };
}
