const messages = {
  SSH_AUTH: 'Docker 连接的 SSH 凭据未通过认证',
  HOST_KEY: 'SSH 主机指纹与已确认值不一致，Docker 连接已中止',
  SSH_UNAVAILABLE: 'Docker 所在服务器的 SSH 连接不可达',
  FORWARD_DENIED: 'SSH 服务拒绝 Unix socket 转发，请核对转发策略',
  FORWARD_UNSUPPORTED: 'SSH 服务不支持 Unix socket 转发',
  SOCKET_PERMISSION: '当前用户没有访问 Docker socket 的权限',
  SOCKET_UNAVAILABLE: '无法连接 Docker socket，请核对 daemon、路径和权限',
  ENGINE_PERMISSION: 'Docker Engine 拒绝访问，请核对引擎授权',
  ENGINE_VERSION: '不支持的 Docker Engine API 版本',
  LOG_DRIVER: '容器配置的日志驱动不支持读取日志',
  ENGINE_PROTOCOL: 'Docker Engine 未返回有效的探测响应',
} as const;

export class DockerAccessError extends Error {
  constructor(readonly code: keyof typeof messages) {
    super(messages[code]);
  }
}

// SSH servers can return arbitrary descriptions. Only expose known classifications.
export function forwardError(error: Error & { reason?: number }) {
  if (error.reason === 1) return new DockerAccessError('FORWARD_DENIED');
  if (error.reason === 3) return new DockerAccessError('FORWARD_UNSUPPORTED');
  if (/permission denied|access denied/i.test(error.message))
    return new DockerAccessError('SOCKET_PERMISSION');
  return new DockerAccessError('SOCKET_UNAVAILABLE');
}

export function dockerAccessFailure(error: unknown) {
  if (error instanceof DockerAccessError) return error;
  if (
    error &&
    typeof error === 'object' &&
    'diagnostic' in error &&
    error.diagnostic instanceof DockerAccessError
  )
    return error.diagnostic;
}

export function dockerDiagnostic(error: unknown, fallback: string) {
  return dockerAccessFailure(error)?.message ?? fallback;
}
