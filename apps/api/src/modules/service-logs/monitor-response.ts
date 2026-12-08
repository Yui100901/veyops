import { ConflictException, NotFoundException } from '@nestjs/common';
import type { Kysely, Transaction } from 'kysely';
import type { Database } from '../../core/database/schema';
import { monitorEventQuery } from './monitor-activity';

export async function verifyEventTargets(
  db: Kysely<Database>,
  eventId: string,
  serverIds: string[],
) {
  const event = await monitorEventQuery(db)
    .where('e.id', '=', eventId)
    .select('l.server_id')
    .executeTakeFirst();
  if (!event) throw new NotFoundException('该监控事件已不可用');
  if (serverIds.length !== 1 || serverIds[0] !== event.server_id)
    throw new ConflictException('处置方案的执行目标必须是告警所在服务器');
}

export async function recordMonitorResponse(
  tx: Transaction<Database>,
  eventId: string,
  planId: string,
  execution: { runId: string } | { taskId: string },
) {
  const isRun = 'runId' in execution;
  const id = isRun ? execution.runId : execution.taskId;
  const saved = await tx
    .insertInto('service_monitor_responses')
    .values({
      id,
      event_id: eventId,
      plan_id: planId,
      run_id: isRun ? id : null,
      task_id: isRun ? null : id,
      created_at: Date.now(),
    })
    .onConflict((c) => c.column('id').doNothing())
    .returning('id')
    .executeTakeFirst();
  if (!saved) {
    const original = await tx
      .selectFrom('service_monitor_responses')
      .select('event_id')
      .where('id', '=', id)
      .executeTakeFirstOrThrow();
    if (original.event_id !== eventId) throw new ConflictException('此操作已关联另一个监控事件');
  }
}
