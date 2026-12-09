import type { ServiceLogType } from '../../modules/service-logs/service-log-config';

export interface ServiceLogSchema {
  service_monitors: {
    id: string;
    name: string;
    project_id: string | null;
    service_id: string | null;
    runtime_name: string | null;
    revision: number;
  };
  service_log_sources: {
    id: string;
    monitor_id: string;
    project_id: string | null;
    service_id: string | null;
    selector_json: string;
    monitor_enabled: number;
    alerts_enabled: number;
    removed_at: number | null;
    server_id: string;
    type: ServiceLogType;
    enabled: number;
    read_from: number;
    next_at: number;
    lease: string | null;
    lease_until: number;
    attempted_at: number | null;
    succeeded_at: number | null;
    error: string | null;
  };
  service_log_streams: {
    source_id: string;
    instance_id: string;
    cursor: string;
    updated_at: number;
  };
  service_log_entries: {
    id: string;
    source_id: string;
    instance_id: string;
    instance_name: string;
    at: number;
    stream: 'combined' | 'journal' | 'stdout' | 'stderr';
    message: string;
  };
}
