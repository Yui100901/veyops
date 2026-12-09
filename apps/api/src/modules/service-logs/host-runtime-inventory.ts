import { BadRequestException } from '@nestjs/common';
import { shellQuote } from '../pipelines/pipeline.validation';
import { parseMonitorSelector, type MonitorSelector } from './monitor-selector';
import type { ServiceLogType } from './service-log-config';

export type RuntimeAction = 'START' | 'STOP' | 'RESTART' | 'RENAME' | 'REMOVE';
export interface HostRuntime {
  id: string;
  name: string;
  type: ServiceLogType;
  image: string | null;
  status: 'RUNNING' | 'STOPPED' | 'FAILED' | 'RESTARTING' | 'UNKNOWN';
  active: boolean;
  detail: string;
  runtimeLabel?: string;
  composeProject?: string;
  composeService?: string;
}

const dockerId = /^[a-f0-9]{64}$/;
const filesMarker = 'VEYOPS_UNIT_FILES';
export function inventoryCommand() {
  const flags = ' --type=service --full --no-legend --no-pager';
  // A stopped unit may have been unloaded by systemd. Include installed unit files as well.
  return [
    'systemctl list-units --all --plain' + flags,
    'echo ' + filesMarker,
    'systemctl list-unit-files' + flags,
  ].join(' && ');
}

export function validateRuntimeId(type: ServiceLogType, id: string) {
  if (type === 'SYSTEMD') {
    parseMonitorSelector({ kind: 'SYSTEMD_UNIT', unit: id }, type, null);
    if (!id.startsWith('-') && !id.endsWith('@.service')) return;
  } else if (type === 'DOCKER' && dockerId.test(id)) return;
  throw new BadRequestException('服务实例标识无效');
}

function systemdInventory(output: string) {
  const units = new Map<string, HostRuntime>();
  let files = false;
  for (const raw of output.split(/\r?\n/)) {
    if (raw.trim() === filesMarker) {
      files = true;
      continue;
    }
    const [name, load, active, sub] = raw.trim().split(/\s+/);
    if (!name?.endsWith('.service') || name.endsWith('@.service') || name.startsWith('-')) continue;
    let status: HostRuntime['status'] = 'UNKNOWN';
    let detail = load ?? '';
    if (files) {
      if (units.has(name) || load === 'alias') continue;
      status = 'STOPPED';
    } else {
      if (load === 'not-found') continue;
      if (active === 'failed' || load === 'error') status = 'FAILED';
      else if (sub?.startsWith('auto-restart')) status = 'RESTARTING';
      else if (active === 'active' || active === 'reloading') status = 'RUNNING';
      else if (active === 'inactive' || active === 'deactivating') status = 'STOPPED';
      detail = [active, sub].filter(Boolean).join(' / ');
    }
    units.set(name, {
      type: 'SYSTEMD',
      id: name,
      name,
      image: null,
      status,
      detail,
      active: !files && ['active', 'activating', 'reloading', 'refreshing'].includes(active ?? ''),
    });
  }
  if (!files) throw new Error('systemd 单元清单格式无效');
  return [...units.values()];
}
export function parseRuntimeInventory(output: string) {
  return systemdInventory(output).sort((a, b) => a.name.localeCompare(b.name));
}
export type RuntimeIdentity = Pick<
  HostRuntime,
  'id' | 'name' | 'type' | 'runtimeLabel' | 'composeProject' | 'composeService'
> & {
  engineId?: string;
  logDriver?: string;
  tty?: boolean;
  invocation?: string;
  journalState?: string;
};

export function runtimeIdentityCommand(type: 'SYSTEMD', id: string) {
  validateRuntimeId(type, id);
  return (
    'systemctl show --property=Id,LoadState,ActiveState,InvocationID,StateChangeTimestampMonotonic -- ' +
    shellQuote(id)
  );
}

export function parseRuntimeIdentity(
  type: 'SYSTEMD',
  id: string,
  output: string,
): RuntimeIdentity | null {
  {
    const lines = output.trim().split(/\r?\n/);
    const field = (key: string) =>
      lines.find((s) => s.startsWith(key + '='))?.slice(key.length + 1);
    if (!field('LoadState')) throw new Error('无效单元信息');
    if (field('LoadState') === 'not-found' || field('Id') !== id) return null;
    const reported = field('InvocationID');
    if (reported && !/^[0-9a-f]{32}$/.test(reported)) throw new Error('无效 systemd 调用标识');
    if (output.length > 2048) throw new Error('无效单元信息');
    // Inactive units retain their historical tail even if systemd still reports an old ID.
    const invocation =
      field('ActiveState') !== 'inactive' && reported && !/^0+$/.test(reported)
        ? reported
        : undefined;
    return { type, id, name: id, invocation, journalState: output.trimEnd() };
  }
}

export function matchesRuntimeSelector(
  item: RuntimeIdentity,
  selector: MonitorSelector,
  runtimeName: string | null,
) {
  switch (selector.kind) {
    case 'RUNTIME_NAME':
      if (!runtimeName) return false;
      return item.type === 'SYSTEMD'
        ? item.name === runtimeName + '.service'
        : (item.runtimeLabel || item.name) === runtimeName;
    case 'SYSTEMD_UNIT':
      return item.type === 'SYSTEMD' && item.name === selector.unit;
    case 'COMPOSE_SERVICE':
      return (
        item.type === 'DOCKER' &&
        item.composeProject === selector.project &&
        item.composeService === selector.service
      );
    case 'CONTAINER_NAME':
      return item.type === 'DOCKER' && item.name === selector.name;
  }
}

export function serviceActionCommand(type: 'SYSTEMD', id: string, action: RuntimeAction) {
  validateRuntimeId(type, id);
  if (!['START', 'STOP', 'RESTART'].includes(action)) throw new BadRequestException('服务操作无效');
  const executable = 'systemctl --no-ask-password ';
  return executable + action.toLowerCase() + ' -- ' + shellQuote(id);
}
export function serviceLogsCommand(type: 'SYSTEMD', id: string, limit: number) {
  validateRuntimeId(type, id);
  if (!Number.isInteger(limit) || limit < 1 || limit > 200)
    throw new BadRequestException('日志行数须为 1 至 200');
  return (
    'journalctl --system --no-pager --output=short-iso --lines=' +
    limit +
    ' --unit=' +
    shellQuote(id)
  );
}

export const changedJournalState = 'VEYOPS_RUNTIME_UNIT_CHANGED';

export function bindJournalInvocation(command: string, item: RuntimeIdentity) {
  if (!item.journalState) return command;
  const read = item.invocation
    ? command + ' _SYSTEMD_INVOCATION_ID=' + shellQuote(item.invocation)
    : command;
  // A stopped unit can start while journalctl is running. Only return the captured stdout
  // if its observed identity and state still match, even when there was no invocation ID.
  return [
    read + ' || exit $?',
    'current="$(' + runtimeIdentityCommand('SYSTEMD', item.id) + ')" || exit $?',
    '[ "$current" = ' +
      shellQuote(item.journalState) +
      ' ] || { echo ' +
      changedJournalState +
      ' >&2; exit 1; }',
  ].join('\n');
}
