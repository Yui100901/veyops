export const configFilesPath = '/config-files';
export const validations = { NONE: '不校验', JSON: 'JSON 语法', INI: 'INI 语法' };
export const fileStates = {
  SAME: '内容相同',
  DIFFERENT: '内容不同',
  MISSING: '文件不存在',
  MISSING_PARENT: '父目录不存在',
  DENIED: '无权读取',
  OFFLINE: '主机不可达',
  UNSAFE: '路径或文件类型不安全',
  UNSUPPORTED: '不支持的文件',
  TOO_LARGE: '超过大小限制',
  CHANGED: '读取期间发生变化',
  ERROR: '读取失败',
};
export type FileValidation = keyof typeof validations;
export type FileTarget = {
  serverId: string;
  name: string;
  state: keyof typeof fileStates;
  digest: string | null;
  diff?: {
    lines: {
      kind: 'context' | 'remove' | 'add';
      oldLine: number | null;
      newLine: number | null;
      text: string;
    }[];
    truncated: boolean;
  };
};
export type FilePreview = {
  id: string;
  path: string;
  sensitive: boolean;
  validation: FileValidation;
  createdAt: number;
  expiresAt: number;
  sourceDigest: string;
  referenceServerId: string | null;
  groupId: string | null;
  targets: FileTarget[];
  taskId: string | null;
};
export type FileTask = {
  taskId: string;
  previewId: string;
  path: string;
  sensitive: boolean;
  validation: FileValidation;
  sourceDigest: string;
  mode: 'APPLY' | 'RESTORE';
  targets: {
    serverId: string;
    name: string;
    status: string;
    canRetry: boolean;
    canRestore: boolean;
    restored: boolean;
    restoreTaskId: string | null;
  }[];
};
