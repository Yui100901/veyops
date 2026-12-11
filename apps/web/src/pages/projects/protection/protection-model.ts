export interface DatabaseEndpoint {
  serverId: string;
  port: number;
  database: string;
  credentialId?: string;
}

export interface ProtectionConfig {
  revision: number;
  source: DatabaseEndpoint;
  storage: { serverId: string; directory: string };
  validation: DatabaseEndpoint | null;
  check: { schema: string; table: string; column?: string; value?: string } | null;
  cron: string | null;
  timeZone: string;
  retentionDays: number;
  nextAt: number | null;
}

export interface BackupCopy {
  id: string;
  taskId: string;
  createdAt: number;
  sourceServerId: string;
  sourceDatabase: string;
  storageServerId: string;
  path: string;
  size: number;
  sha256: string;
  pinned: boolean;
  status: 'AVAILABLE' | 'DELETING' | 'DELETED';
  lastVerifiedAt: number | null;
}

export interface ProtectionJob {
  taskId: string;
  kind: 'BACKUP' | 'VERIFY' | 'CLEANUP';
  status: string;
  copyId: string | null;
  createdAt: number;
  finishedAt: number | null;
  errorCode: string | null;
  validationDatabase: string | null;
  validationServerId: string | null;
}

export interface ProtectionSummary {
  config: ProtectionConfig | null;
  latestBackup: BackupCopy | null;
  latestVerification: ProtectionJob | null;
  copies: BackupCopy[];
  jobs: ProtectionJob[];
}

export const jobNames = { BACKUP: '异机备份', VERIFY: '恢复演练', CLEANUP: '清理过期副本' };
export const copyStates = { AVAILABLE: '已存放', DELETING: '清理中', DELETED: '已清理' };
export const jobErrors: Record<string, string> = {
  BACKUP_FAILED: '源库导出失败',
  TOOL_VERSION_MISMATCH: '核对 pg_dump、pg_restore 及数据库主版本后重新提交',
  STORAGE_FAILED: '异机存储失败',
  INTEGRITY_FAILED: '副本完整性校验失败',
  ISOLATION_FAILED: '验证环境隔离检查失败',
  RESTORE_FAILED: '验证库恢复失败',
  CHECK_FAILED: '恢复后的只读核验失败',
  CLEANUP_FAILED: '副本清理失败',
  AUTHORIZATION_CHANGED: '服务器或凭据授权已变更',
};
