import { existsSync, readFileSync } from 'node:fs';
import { join } from 'node:path';
import { CompiledQuery, type Transaction } from 'kysely';
import { workspaceRoot } from '../../core/config';
import type { Database } from '../../core/database/schema';

type Plan = { events: string; notices: string; mail: string };
const plans = new Map<string, Plan>();

function loadPlan(dialect: string): Plan {
  const cached = plans.get(dialect);
  if (cached) return cached;
  const packaged = join(__dirname, 'task-notice-sql');
  const dir = existsSync(packaged) ? packaged : join(workspaceRoot, 'internal/tasknotice/sql');
  const read = (file: string) => readFileSync(join(dir, file), 'utf8');
  const tokens = (JSON.parse(read('dialects.json')) as Record<string, Record<string, string>>)[
    dialect
  ];
  if (!tokens) throw new Error('Unsupported task notification database');
  const statement = (file: string) => {
    const sql = read(file).replace(/\{\{(\w+)\}\}/g, (_, key: string) => {
      if (!Object.hasOwn(tokens, key)) throw new Error('Unknown task notification SQL token');
      return tokens[key];
    });
    return dialect === 'sqlite' ? sql.replace(/\$\d+/g, '?') : sql;
  };
  const plan = {
    events: statement('events.sql'),
    notices: statement('notices.sql'),
    mail: statement('mail.sql'),
  };
  plans.set(dialect, plan);
  return plan;
}

export async function recordTaskNotices(
  tx: Transaction<Database>,
  dialect: string,
  taskId: string,
  now: number,
) {
  const plan = loadPlan(dialect);
  const events = await tx.executeQuery<{ id: string }>(
    CompiledQuery.raw(plan.events, [taskId, now]),
  );
  for (const event of events.rows) {
    await tx.executeQuery(CompiledQuery.raw(plan.notices, [event.id]));
    await tx.executeQuery(CompiledQuery.raw(plan.mail, [event.id]));
  }
}
