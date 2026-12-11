import { BadRequestException } from '@nestjs/common';
import { execFile } from 'node:child_process';
import { isAbsolute } from 'node:path';
import { promisify } from 'node:util';
import { upcomingTimes } from '../operation-schedules/operation-schedule-time';

const exec = promisify(execFile);

export async function graphCronSlots(cron: string, timeZone: string, now: number, count: number) {
  const binary = process.env.VEYOPS_GRAPH_GO_BINARY;
  if (!binary) return upcomingTimes({ type: 'CRON', cron, timeZone }, now, now, count);
  if (!isAbsolute(binary)) throw new Error('Go 执行图程序需要使用绝对路径');
  const { stdout } = await exec(
    binary,
    ['graph-cron', cron, timeZone, String(now), String(count)],
    {
      timeout: 10_000,
      maxBuffer: 1024,
      windowsHide: true,
    },
  );
  const slots: unknown = JSON.parse(stdout);
  if (Array.isArray(slots) && slots.length === 0)
    throw new BadRequestException('Cron 表达式无效或没有可计算的未来执行时间');
  if (
    !Array.isArray(slots) ||
    slots.length !== count ||
    !slots.every((slot, i) => Number.isSafeInteger(slot) && slot > (i ? slots[i - 1] : now))
  )
    throw new Error('Go 执行图调度时间无效');
  return slots as number[];
}
