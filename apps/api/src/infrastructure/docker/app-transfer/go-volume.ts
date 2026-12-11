import { execFile } from 'node:child_process';
import { isAbsolute } from 'node:path';
import type { DockerEngine } from '../engine';
import { check } from './types';

type VolumeCopy = {
  operation: 'capture' | 'restore';
  engineID: string;
  owner: string;
  volume: string;
  helper: string;
  path: string;
  file: string;
  limit: number;
  sha256?: string;
};
type Receipt = { bytes: number; sha256: string };

export function goVolumeCopy(
  binary: string,
  e: DockerEngine,
  request: VolumeCopy,
): Promise<Receipt> {
  check(isAbsolute(binary) && e.buildEndpoint, 'Go 卷传输程序或 Engine 端点未配置');
  const input = JSON.stringify({ ...request, endpoint: e.buildEndpoint() });
  check(Buffer.byteLength(input) <= 1024 ** 2, '卷传输参数过大');
  return new Promise((resolve, reject) => {
    const unknown = () => Object.assign(new Error('Go 卷写入回执未知'), { code: 'EPIPE' });
    const child = execFile(
      binary,
      ['app-volume-copy'],
      { signal: e.signal, windowsHide: true, maxBuffer: 8192 },
      (err, out) => {
        if (err) {
          reject(
            (err.killed || err.signal) && request.operation === 'restore'
              ? unknown()
              : new Error('Go 卷传输校验或执行失败'),
          );
          return;
        }
        try {
          const r = JSON.parse(out);
          if (r.unknown === true) throw unknown();
          check(
            Number.isSafeInteger(r.bytes) &&
              r.bytes > 0 &&
              r.bytes <= request.limit &&
              /^[0-9a-f]{64}$/.test(r.sha256),
            'Go 卷传输回执无效',
          );
          if (request.operation === 'restore')
            check(r.bytes === request.limit && r.sha256 === request.sha256, 'Go 卷写入摘要不匹配');
          resolve({ bytes: r.bytes, sha256: r.sha256 });
        } catch (error) {
          reject(error);
        }
      },
    );
    child.stdin?.on('error', () => reject(new Error('Go 卷传输请求失败')));
    child.stdin?.end(input);
  });
}
