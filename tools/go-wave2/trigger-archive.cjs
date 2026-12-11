const assert = require('node:assert/strict');
const id = (n) => '10000000-0000-4000-8000-' + String(n).padStart(12, '0');
const pipeline = id(80);
const trigger = id(81);
const projectedEvent = 'legacy:' + id(82);
const task = id(3);

async function seedTriggerArchive(env, project) {
  let query, close;
  if (env.DATABASE_CLIENT === 'postgres') {
    const { Client } = require('pg');
    const db = new Client({ connectionString: env.DATABASE_URL });
    await db.connect();
    query = (sql, args = []) => {
      let i = 0;
      return db.query(
        sql.replace(/\?/g, () => '$' + ++i),
        args,
      );
    };
    close = () => db.end();
  } else {
    const db = require('better-sqlite3')(env.DATABASE_PATH);
    db.pragma('foreign_keys = ON');
    query = (sql, args = []) => db.prepare(sql).run(...args);
    close = () => db.close();
  }
  try {
    await query('begin');
    await query(
      "insert into pipelines(id,project_id,service_id,name,created_at,updated_at) values(?,?,?,'archived',0,0)",
      [pipeline, project, id(2)],
    );
    await query(
      "insert into environments(id,project_id,name,slug,created_at,updated_at) values(?,?,'archive','archived-hook-fixture',0,0)",
      [id(83), project],
    );
    await query(
      `insert into pipeline_webhooks(pipeline_id,pipeline_version,configuration_hash,environment_id,secret_credential_id,created_by,branch,repository_key,created_at,updated_at)
      select ?,1,'h',?,c.id,u.id,'main','archive',0,0 from credentials c join users u on u.username='root' where c.name='Baseline signature'`,
      [pipeline, id(83)],
    );
    await query(
      `insert into pipeline_triggers(id,pipeline_id,kind,version,environment_id,branch,repository_id,owner_id,configuration_hash,repository_hash,timing_json,mode,build_current,status,anchor_at,failures)
      select ?,?,'POLL',1,?,'main','archive',id,'h','h','{}','BUILD_ONLY',0,'ACTIVE',0,0 from users where username='root'`,
      [trigger, pipeline, id(83)],
    );
    await query(
      "insert into pipeline_trigger_history(id,pipeline_id,kind,status,task_id,trigger_id,created_at) values(?,?,'WEBHOOK','QUEUED',?,?,1)",
      [projectedEvent, pipeline, task, trigger],
    );
    const run = id(84),
      original = id(85),
      duplicate = id(86),
      rule = id(6);
    await query(
      `insert into execution_flow_runs(id,project_id,graph_id,version,flow_id,flow_name,created_by,idempotency_key,request_hash,configuration_hash,inputs_json,status,created_at)
      select ?,g.project_id,g.id,1,t.flow_id,'flow',t.created_by,'a','h','h','{}','SUCCESS',0 from execution_graphs g join execution_graph_triggers t on t.project_id=g.project_id where t.id=?`,
      [run, rule],
    );
    await query(
      "insert into execution_graph_trigger_events(id,trigger_id,event_key,request_hash,status,run_id,input_value,resolved_inputs,created_at) values(?,?,'first','h','QUEUED',?,'{}','{}',1)",
      [original, rule, run],
    );
    await query('insert into execution_graph_trigger_event_runs(event_id,run_id) values(?,?)', [
      original,
      run,
    ]);
    await query(
      "insert into execution_graph_trigger_events(id,trigger_id,event_key,request_hash,status,duplicate_of,created_at) values(?,?,'repeat','h','DUPLICATE',?,2)",
      [duplicate, rule, original],
    );
    await query('commit');
  } finally {
    await close();
  }
}

async function checkTriggerArchive(api, cookie, project) {
  const root = api.replace(/\/auth$/, '') + '/projects/' + project + '/execution-graph';
  const get = async (path) => {
    const res = await fetch(root + path, { headers: { cookie } });
    assert.equal(res.status, 200);
    return (await res.json()).data;
  };
  const archived = await get('/legacy-pipelines/' + pipeline + '/trigger-history');
  assert.deepEqual(
    archived.map((e) => [e.id, e.taskId, e.triggerId]),
    [[projectedEvent, task, trigger]],
  );
  const events = await get('/triggers/' + id(6) + '/events');
  assert.deepEqual(
    events.map((e) => [e.eventId, e.runStatus, e.runs[0].runId]),
    [
      ['repeat', 'SUCCESS', id(84)],
      ['first', 'SUCCESS', id(84)],
    ],
  );
  assert.equal(events[0].duplicateOf, id(85));
  assert.deepEqual(events[0].metadata, {});
  const foreign = await fetch(
    root.replace(project, id(87)) + '/legacy-pipelines/' + pipeline + '/trigger-history',
    { headers: { cookie } },
  );
  assert.equal(foreign.status, 404);
}
module.exports = { seedTriggerArchive, checkTriggerArchive };
