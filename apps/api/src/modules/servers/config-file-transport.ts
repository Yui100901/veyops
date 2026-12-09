import { Injectable } from '@nestjs/common';
import { createHash } from 'node:crypto';
import { SshService, type SshTarget } from '../../infrastructure/ssh/ssh.service';
import { shellQuote } from '../pipelines/pipeline.validation';
import { configFileAgent } from './config-file-agent';

export const maxConfigFileBytes = 256 * 1024;
export type ConfigFileValidation = 'NONE' | 'JSON' | 'INI';
export type FileReadState =
  | 'PRESENT'
  | 'MISSING'
  | 'MISSING_PARENT'
  | 'DENIED'
  | 'OFFLINE'
  | 'UNSAFE'
  | 'UNSUPPORTED'
  | 'TOO_LARGE'
  | 'CHANGED'
  | 'ERROR';

export interface FileReading {
  state: FileReadState;
  digest: string | null;
  token: string | null;
  content?: string;
}

export interface FileWriteResult {
  status: 'APPLIED' | 'RESTORED' | 'CONFLICT' | 'VALIDATION_FAILED' | 'FAILED' | 'UNKNOWN';
  digest: string | null;
}

export interface ConfigFileApply {
  path: string;
  expected: FileReading;
  content: string;
  create: boolean;
  validation: ConfigFileValidation;
  operationId: string;
}

interface RestoreRequest {
  path: string;
  operationId: string;
}

export function validConfigFilePath(value: string) {
  if (typeof value !== 'string' || !value.startsWith('/') || Buffer.byteLength(value) > 4096)
    return false;
  const parts = value.slice(1).split('/');
  return (
    !['dev', 'proc', 'sys'].includes(parts[0]) &&
    [...value].every((char) => char.charCodeAt(0) > 31 && char.charCodeAt(0) !== 127) &&
    parts.every((part) => !['', '.', '..', '.veyops-config-state'].includes(part))
  );
}

const hex = (value: unknown): value is string =>
  typeof value === 'string' && /^[a-f0-9]{64}$/.test(value);
const validOperation = (id: string) => /^[a-f0-9]{8}(-[a-f0-9]{4}){3}-[a-f0-9]{12}$/i.test(id);
const unread = (state: FileReadState): FileReading => ({ state, digest: null, token: null });
const readErrors: FileReadState[] = [
  'MISSING_PARENT',
  'DENIED',
  'UNSAFE',
  'UNSUPPORTED',
  'TOO_LARGE',
  'CHANGED',
  'ERROR',
];
const writeErrors: FileWriteResult['status'][] = [
  'CONFLICT',
  'VALIDATION_FAILED',
  'FAILED',
  'UNKNOWN',
];

// Isolated mode prevents host PYTHONPATH / sitecustomize from changing the private protocol.
const command = 'exec python3 -I -S -c ' + shellQuote(configFileAgent);

@Injectable()
export class ConfigFileTransport {
  constructor(private readonly ssh: SshService) {}

  private async request(target: SshTarget, input: object, signal?: AbortSignal) {
    const reply = await this.ssh.execute(target, command, {
      stdin: JSON.stringify(input) + '\n',
      timeout: 25,
      signal,
      captureStdout: true,
    });
    if (reply.exitCode !== 0 || !reply.stdout) return null;
    try {
      const value = JSON.parse(reply.stdout);
      return value && typeof value === 'object' ? (value as Record<string, unknown>) : null;
    } catch {
      return null;
    }
  }

  async read(
    target: SshTarget,
    path: string,
    includeContent: boolean,
    signal?: AbortSignal,
  ): Promise<FileReading> {
    if (!validConfigFilePath(path)) return unread('UNSAFE');
    let result;
    try {
      result = await this.request(target, { action: 'read', path, includeContent }, signal);
    } catch {
      return unread('OFFLINE');
    }
    if (!result) return unread('ERROR');
    if (result.state === 'MISSING' && hex(result.token))
      return { state: 'MISSING', digest: null, token: result.token };
    if (result.state === 'PRESENT' && hex(result.token) && hex(result.digest)) {
      if (
        includeContent &&
        (typeof result.content !== 'string' ||
          Buffer.byteLength(result.content) > maxConfigFileBytes ||
          createHash('sha256').update(result.content).digest('hex') !== result.digest)
      )
        return unread('ERROR');
      return {
        state: 'PRESENT',
        token: result.token,
        digest: result.digest,
        ...(includeContent && { content: result.content as string }),
      };
    }
    return unread(
      readErrors.includes(result.state as FileReadState)
        ? (result.state as FileReadState)
        : 'ERROR',
    );
  }

  async apply(
    target: SshTarget,
    req: ConfigFileApply,
    signal?: AbortSignal,
  ): Promise<FileWriteResult> {
    if (!validConfigFilePath(req.path) || !validOperation(req.operationId))
      return { status: 'FAILED', digest: null };
    if (Buffer.byteLength(req.content) > maxConfigFileBytes || req.content.includes('\0'))
      return { status: 'VALIDATION_FAILED', digest: null };
    const { state, digest, token } = req.expected;
    if (
      !hex(token) ||
      !(
        (state === 'PRESENT' && hex(digest)) ||
        (state === 'MISSING' && digest === null && req.create)
      )
    )
      return { status: 'CONFLICT', digest: null };
    return this.write(
      target,
      {
        action: 'apply',
        path: req.path,
        operationId: req.operationId,
        content: req.content,
        create: req.create,
        validation: req.validation,
        expected: { state, digest, token },
      },
      'APPLIED',
      signal,
    );
  }

  async restore(
    target: SshTarget,
    req: RestoreRequest,
    signal?: AbortSignal,
  ): Promise<FileWriteResult> {
    if (!validConfigFilePath(req.path) || !validOperation(req.operationId))
      return { status: 'FAILED', digest: null };
    return this.write(
      target,
      { action: 'restore', path: req.path, operationId: req.operationId },
      'RESTORED',
      signal,
    );
  }

  private async write(
    target: SshTarget,
    input: object,
    success: 'APPLIED' | 'RESTORED',
    signal?: AbortSignal,
  ): Promise<FileWriteResult> {
    try {
      const result = await this.request(target, input, signal);
      if (
        result?.status === success &&
        (hex(result.digest) || (success === 'RESTORED' && result.digest === null))
      )
        return { status: success, digest: result.digest };
      if (result && writeErrors.includes(result.status as FileWriteResult['status']))
        return { status: result.status as FileWriteResult['status'], digest: null };
    } catch {
      // A disconnected SSH channel may already have published the rename.
    }
    return { status: 'UNKNOWN', digest: null };
  }
}
