export const levels = ['TRACE', 'DEBUG', 'INFO', 'WARN', 'ERROR', 'FATAL'];
export const outcome: Record<string, string> = {
  PENDING: '待提取',
  INVALID: '无效值',
  TOO_LONG: '日志过长',
  TIMEOUT: '解析超时',
  FAILED: '派生失败',
  DISABLED: '规则已停用',
  APPLIED: '已提取',
  UNMATCHED: '未匹配',
  MATCHED: '已匹配',
};
