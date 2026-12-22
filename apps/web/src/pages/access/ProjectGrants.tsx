import { PropertyRules } from '../resources/PropertyRules';
import { ResourceLogs } from '../resources/ResourceLogs';
import { EventTimeline, EventSubscriptions } from '../resources/ResourceEvents';
import { useState } from 'react';
import { message, post, useResource } from '../../api';
import { Confirm, ErrorBanner, Field, Loading, RefreshButton, Section } from '../../components';
import {
  ResourceLink,
  ResourcePicker,
  type ResourceItem,
  type ResourceRef,
} from '../../ResourceReferences';
import type { ManagedUser } from '../../models';
import type { Capability, Descriptor, Value } from '../nodes/model';
import type { Resource, ResourceCatalog } from './resource-access';

const labels = {
  READ: '读取数据',
  LOG: '查看日志',
  SUBSCRIBE: '订阅事件',
  CONTROL: '手动控制',
  AUTOMATE: '自动执行',
};
type Purpose = keyof typeof labels;
type Terms = {
  subjectId: string;
  ref: ResourceRef;
  purpose: Purpose;
  capability: { id: string; version: number };
  parameters?: Record<string, Value[]>;
  fields?: string[];
  approverId?: string;
  ruleId?: string;
  entryId?: string;
};
type Grant = Terms & {
  name: string;
  id: string;
  status: 'PENDING' | 'ACTIVE' | 'REVOKED';
  targets: string[];
  revision: number;
};
type Input = { terms: Terms; replaceId?: string; expectedRevision?: number };
const grantPath = (project: string) =>
  '/projects/' + encodeURIComponent(project) + '/resources/grants';

function chooseValue(field: Descriptor, value: string): Value {
  if (field.type === 'boolean') return value === 'true';
  if (field.type === 'number' || field.type === 'integer') return Number(value);
  return value;
}

function ParameterAllowlist({
  fields,
  values,
  onChange,
}: {
  fields: Descriptor[];
  values: Record<string, Value[]>;
  onChange: (values: Record<string, Value[]>) => void;
}) {
  return (
    <div className="access-grid">
      {fields.map((f) => {
        const choices = f.type === 'boolean' ? [true, false] : f.options;
        const current = values[f.key] ?? [];
        const change = (next: Value[]) => {
          const copy = { ...values };
          if (next.length) copy[f.key] = next;
          else delete copy[f.key];
          onChange(copy);
        };
        return choices ? (
          <fieldset key={f.key} className="access-choices">
            <legend>允许的{f.label}</legend>
            {choices.map((v) => (
              <label key={String(v)} className="checkbox-row">
                <input
                  type="checkbox"
                  checked={current.includes(v)}
                  onChange={(e) =>
                    change(e.target.checked ? [...current, v] : current.filter((k) => k !== v))
                  }
                />
                {v === true ? '是' : v === false ? '否' : v}
              </label>
            ))}
          </fieldset>
        ) : (
          <Field
            key={f.key}
            label={'允许的' + f.label}
            hint="输入一个允许值。可通过多次授权分别许可其他取值。"
          >
            <input
              type={f.type === 'text' ? 'text' : 'number'}
              min={f.min}
              max={f.max}
              step={f.type === 'number' ? 'any' : 1}
              value={String(current[0] ?? '')}
              onChange={(e) =>
                change(e.target.value === '' ? [] : [chooseValue(f, e.target.value)])
              }
            />
          </Field>
        );
      })}
    </div>
  );
}

function GrantEditor({
  users,
  issuer,
  project,
  editing,
  done,
}: {
  users: ManagedUser[];
  issuer: string;
  project: string;
  editing?: Grant;
  done: () => void;
}) {
  const [subject, setSubject] = useState(editing?.subjectId ?? '');
  const [item, setItem] = useState<ResourceItem>();
  const [purpose, setPurpose] = useState<Purpose>(editing?.purpose ?? 'READ');
  const [key, setKey] = useState('');
  const [error, setError] = useState('');
  const [busy, setBusy] = useState(false);
  const [rule, setRule] = useState(editing?.ruleId ?? '');
  const [entry, setEntry] = useState(editing?.entryId ?? '');
  const [approver, setApprover] = useState(editing?.approverId ?? '');
  const [params, setParams] = useState<Record<string, Value[]>>(editing?.parameters ?? {});
  const [fields, setFields] = useState<string[]>(editing?.fields ?? []);
  const [preview, setPreview] = useState<{ stamp: string; input: Input; size: number }>();
  const cap = item?.capabilities?.find((c) => c.key + '@' + c.version === key);
  const detail = useResource<Capability>(
    cap ? '/node-capabilities/' + encodeURIComponent(cap.key) + '/' + cap.version : null,
  );
  const action = purpose === 'CONTROL' || purpose === 'AUTOMATE';
  const node = item?.ref.kind === 'NODE' || item?.ref.kind === 'NODE_GROUP';
  const url = grantPath(project);
  const reset = () => {
    setParams({});
    setFields([]);
  };
  function pick(target: ResourceItem) {
    setItem(target);
    const first =
      target.capabilities?.find(
        (c) => c.key === editing?.capability.id && c.version === editing.capability.version,
      ) ?? target.capabilities?.[0];
    setKey(first ? first.key + '@' + first.version : '');
    if (target.ref.kind !== 'NODE' && target.ref.kind !== 'NODE_GROUP') setPurpose('READ');
    if (!editing || editing.ref.id !== target.ref.id) reset();
  }
  async function submit() {
    if (busy || !item) return;
    setBusy(true);
    setError('');
    try {
      if (preview) {
        await post(url, { ...preview.input, stamp: preview.stamp });
        done();
        return;
      }
      const terms: Terms = {
        subjectId: subject,
        purpose,
        ref: item.ref,
        capability: { id: cap?.key ?? '', version: cap?.version ?? 0 },
        ...(action ? { parameters: params, approverId: approver } : { fields }),
        ...(purpose === 'AUTOMATE' ? { ruleId: rule, entryId: entry } : {}),
      };
      const input = {
        terms,
        ...(editing ? { replaceId: editing.id, expectedRevision: editing.revision } : {}),
      };
      const data = await post<{ stamp: string; scope: { targets: string[] } }>(
        url + '/preview',
        input,
      );
      setPreview({ input, stamp: data.stamp, size: data.scope.targets.length });
    } catch (e) {
      setError(message(e));
      setPreview(undefined);
    } finally {
      setBusy(false);
    }
  }
  return (
    <div className="project-grant-card">
      <h3>{editing ? '修订授权 · ' + editing.name : '新增项目授权'}</h3>
      <fieldset disabled={!!preview || busy} className="project-grant-editor">
        <div className="access-grid">
          <Field label="授权账号" hint="指定范围账号需先获得该项目权限。">
            <select
              disabled={!!editing}
              value={subject}
              onChange={(e) => setSubject(e.target.value)}
            >
              <option value="">选择账号</option>
              {users
                .filter((u) => u.status === 'ACTIVE')
                .map((u) => (
                  <option value={u.id} key={u.id}>
                    {u.username}
                  </option>
                ))}
            </select>
          </Field>
          <Field label="授权用途">
            <select
              value={purpose}
              onChange={(e) => {
                setPurpose(e.target.value as Purpose);
                reset();
              }}
            >
              {(Object.keys(labels) as Purpose[]).map((p) => (
                <option key={p} value={p} disabled={!!item && !node && p !== 'READ'}>
                  {labels[p]}
                </option>
              ))}
            </select>
          </Field>
        </div>
        {item ? (
          <div className="access-item">
            <ResourceLink item={item} />
            <button className="text-button" onClick={() => setItem(undefined)}>
              重新选择
            </button>
          </div>
        ) : (
          <ResourcePicker
            kinds={[
              'NODE',
              'NODE_GROUP',
              'SERVICE',
              'REPOSITORY',
              'ARTIFACT_DEFINITION',
              'ARTIFACT_VERSION',
              'CONTAINER',
            ]}
            onPick={pick}
          />
        )}
        {node && (
          <Field label="许可能力版本">
            <select
              value={key}
              onChange={(e) => {
                setKey(e.target.value);
                reset();
              }}
            >
              <option value="">选择已启用能力</option>
              {item?.capabilities
                ?.filter((c) => c.key !== 'server.exec')
                .map((c) => (
                  <option key={c.key} value={c.key + '@' + c.version}>
                    {c.key} v{c.version}
                  </option>
                ))}
            </select>
          </Field>
        )}
        {detail.data &&
          (action ? (
            <ParameterAllowlist fields={detail.data.fields} values={params} onChange={setParams} />
          ) : (
            <fieldset className="access-choices">
              <legend>允许查看的字段</legend>
              {(detail.data.direction === 'REPORT' ? detail.data.fields : detail.data.result).map(
                (f) => (
                  <label key={f.key} className="checkbox-row">
                    <input
                      type="checkbox"
                      checked={fields.includes(f.key)}
                      onChange={(e) =>
                        setFields(
                          e.target.checked ? [...fields, f.key] : fields.filter((k) => k !== f.key),
                        )
                      }
                    />
                    {f.label}
                  </label>
                ),
              )}
            </fieldset>
          ))}
        {action && (
          <Field label="独立审批人">
            <select value={approver} onChange={(e) => setApprover(e.target.value)}>
              <option value="">无额外审批</option>
              {users
                .filter(
                  (u) =>
                    u.status === 'ACTIVE' &&
                    u.role !== 'VIEWER' &&
                    u.id !== issuer &&
                    u.id !== subject,
                )
                .map((u) => (
                  <option value={u.id} key={u.id}>
                    {u.username}
                  </option>
                ))}
            </select>
          </Field>
        )}
        {purpose === 'AUTOMATE' && (
          <div className="access-grid">
            <Field label="规则 ID">
              <input value={rule} onChange={(e) => setRule(e.target.value)} />
            </Field>
            <Field label="执行入口 ID">
              <input value={entry} onChange={(e) => setEntry(e.target.value)} />
            </Field>
          </div>
        )}
      </fieldset>
      {preview && (
        <p role="status">
          将授予 {users.find((u) => u.id === subject)?.username} 对 {item?.name} 的{labels[purpose]}
          权限，覆盖 {preview.size || 1} 个对象。{editing ? '原授权与未发任务将失效。' : ''}
          {approver && action ? '独立审批通过后生效。' : ''}
        </p>
      )}
      <ErrorBanner error={error || detail.error} />
      <div className="access-item">
        <button
          type="button"
          className="button primary"
          disabled={
            busy ||
            !subject ||
            !item ||
            (node && (!cap || cap.key === 'server.exec' || detail.loading))
          }
          onClick={() => void submit()}
        >
          {preview ? '确认授予' : '预览授权范围'}
        </button>
        {preview && (
          <button className="text-button" disabled={busy} onClick={() => setPreview(undefined)}>
            返回修改
          </button>
        )}
        <button className="text-button" disabled={busy} onClick={done}>
          取消
        </button>
      </div>
    </div>
  );
}

type Result = {
  status: string;
  nodeTargets: { nodeId: string; nodeName: string; status: string; operationId: string }[];
};
function GrantControl({ g, url }: { g: Grant; url: string }) {
  const [chosen, setChosen] = useState<Record<string, number>>({});
  const [preview, setPreview] = useState<{
    previewId: string;
    confirmationId: string;
    members: { id: string; name: string }[];
  }>();
  const [task, setTask] = useState('');
  const [error, setError] = useState('');
  const [busy, setBusy] = useState(false);
  const result = useResource<Result>(
    task ? url + '/tasks/' + task : null,
    1200,
    (v) => !['RUNNING', 'PENDING'].includes(v.status),
  );
  const parameters = Object.fromEntries(
    Object.entries(g.parameters ?? {}).map(([key, values]) => [key, values[chosen[key] ?? 0]]),
  );
  async function run() {
    if (busy) return;
    setBusy(true);
    setError('');
    try {
      if (!preview) {
        const data = await post<{ previewId: string; members: { id: string; name: string }[] }>(
          url + '/actions/preview',
          {
            target: { [g.ref.kind === 'NODE' ? 'nodeId' : 'groupId']: g.ref.id },
            capability: { key: g.capability.id, version: g.capability.version },
            parameters,
          },
        );
        const confirmationId = Array.from(crypto.getRandomValues(new Uint8Array(16)), (v) =>
          v.toString(16).padStart(2, '0'),
        ).join('');
        setPreview({ ...data, confirmationId });
      } else {
        const req = { previewId: preview.previewId, confirmationId: preview.confirmationId };
        const data = await post<{ taskId: string }>(url + '/actions/execute', req);
        setPreview(undefined);
        setTask(data.taskId);
      }
    } catch (e) {
      setError(message(e));
    } finally {
      setBusy(false);
    }
  }
  return (
    <div className="project-grant-card">
      <div className="access-item">
        {Object.entries(g.parameters ?? {}).map(([k, vals]) => (
          <Field key={k} label={k}>
            <select
              disabled={!!preview || busy}
              value={chosen[k] ?? 0}
              onChange={(e) => setChosen({ ...chosen, [k]: Number(e.target.value) })}
            >
              {vals.map((v, i) => (
                <option key={i} value={i}>
                  {String(v)}
                </option>
              ))}
            </select>
          </Field>
        ))}
        <button
          className="button small secondary"
          disabled={busy || !!preview}
          onClick={() => void run()}
        >
          预览授权动作
        </button>
      </div>
      {preview && (
        <Confirm
          title="确认授权动作"
          description={
            g.capability.id +
            ' · ' +
            preview.members.map((m) => m.name).join('、') +
            ' · ' +
            JSON.stringify(parameters)
          }
          onClose={() => {
            setPreview(undefined);
            setError('');
          }}
          error={error}
          busy={busy}
          onConfirm={() => void run()}
        />
      )}
      <ErrorBanner error={result.error || (!preview ? error : '')} />
      {task && (
        <p role="status">
          任务 {task} · {result.data?.status ?? '已提交'}
        </p>
      )}
      {result.data?.nodeTargets.map((t) => (
        <p key={t.operationId}>
          {t.nodeName} · {t.status}
        </p>
      ))}
    </div>
  );
}
function GrantReading({ url }: { url: string }) {
  const [open, setOpen] = useState(false);
  const data = useResource<{
    items: { nodeId: string; observedAt: number; data: Record<string, Value> }[];
  }>(open ? url + '/data' : null);
  return (
    <>
      <button className="text-button" onClick={() => setOpen(!open)}>
        {open ? '收起数据' : '查看授权数据'}
      </button>
      {open && (
        <>
          <ErrorBanner error={data.error} />
          {data.data?.items.map((row) => (
            <p key={row.nodeId}>
              {new Date(row.observedAt).toLocaleString()} ·{' '}
              {Object.entries(row.data)
                .map(([k, v]) => k + ' = ' + String(v))
                .join(' · ')}
            </p>
          ))}
          {data.data && !data.data.items.length && <p>暂无读数</p>}
        </>
      )}
    </>
  );
}
function GrantList({
  project,
  users,
  actor,
}: {
  project: string;
  users?: ManagedUser[];
  actor: string;
}) {
  const url = grantPath(project);
  const grants = useResource<Grant[]>(url);
  const modules = useResource<{ enabled: string[] }>('/modules').data?.enabled ?? [];
  const [editing, setEditing] = useState<Grant | 'new'>();
  const [decision, setDecision] = useState<{ g: Grant; kind: 'approve' | 'revoke' }>();
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState('');
  const done = () => {
    setEditing(undefined);
    void grants.reload();
  };
  async function decide() {
    if (!decision || busy) return;
    setError('');
    setBusy(true);
    try {
      await post(url + '/' + decision.g.id + '/' + decision.kind, {
        expectedRevision: decision.g.revision,
      });
      setDecision(undefined);
      done();
    } catch (e) {
      setError(message(e));
    } finally {
      setBusy(false);
    }
  }
  return (
    <>
      <div className="access-item">
        {users && !editing && (
          <button className="button secondary" onClick={() => setEditing('new')}>
            新增项目授权
          </button>
        )}
        <RefreshButton onClick={grants.reload} />
      </div>
      <ErrorBanner error={grants.error} />
      {grants.loading && <Loading />}
      {editing && users && (
        <GrantEditor
          project={project}
          issuer={actor}
          done={done}
          users={users}
          editing={editing === 'new' ? undefined : editing}
        />
      )}
      {decision && (
        <Confirm
          title={decision.kind === 'approve' ? '审批项目授权' : '撤销项目授权'}
          description={
            decision.g.name +
            ' · ' +
            labels[decision.g.purpose] +
            ' · ' +
            decision.g.capability.id +
            (decision.kind === 'revoke'
              ? '。将阻止未派发的目标。'
              : '。审批通过后将允许已列出的目标与参数。')
          }
          destructive={decision.kind === 'revoke'}
          onClose={() => {
            setDecision(undefined);
            setError('');
          }}
          busy={busy}
          error={error}
          onConfirm={() => void decide()}
        />
      )}
      {grants.data && !grants.data.length && <p>本项目暂无授权记录。</p>}
      {grants.data?.map((g) => {
        const path = url + '/' + g.id;
        return (
          <article key={g.id} className="project-grant-card">
            <div className="access-item">
              <strong>
                {g.name} · {labels[g.purpose]}
              </strong>
              <span>
                {{ ACTIVE: '已生效', PENDING: '待审批', REVOKED: '已撤销' }[g.status]} · 修订{' '}
                {g.revision}
              </span>
            </div>
            <span>
              {users?.find((u) => u.id === g.subjectId)?.username ??
                (g.subjectId === actor ? '本人' : g.subjectId)}{' '}
              · {g.capability.id ? g.capability.id + ' v' + g.capability.version : g.ref.kind} ·{' '}
              {g.targets.length || 1} 个对象
            </span>
            <details>
              <summary>许可范围</summary>
              <p>授权 ID · {g.id}</p>
              <p>资源 · {g.ref.id}</p>
              <p>目标 · {g.targets.join('、') || g.ref.id}</p>
              {g.fields?.length && <p>字段 · {g.fields.join('、')}</p>}
              {g.parameters &&
                Object.entries(g.parameters).map(([k, vals]) => (
                  <p key={k}>
                    {k} · {vals.map(String).join('、')}
                  </p>
                ))}
              {g.ruleId && (
                <p>
                  规则 · {g.ruleId}　入口 · {g.entryId}
                </p>
              )}
            </details>
            <div className="access-item">
              {users && g.status !== 'REVOKED' && (
                <>
                  <button
                    className="text-button"
                    disabled={!!editing}
                    onClick={() => setEditing(g)}
                  >
                    修订
                  </button>
                  <button
                    className="text-button"
                    onClick={() => setDecision({ g, kind: 'revoke' })}
                  >
                    撤销
                  </button>
                </>
              )}
              {g.status === 'PENDING' && actor === g.approverId && (
                <button
                  className="button secondary"
                  onClick={() => setDecision({ g, kind: 'approve' })}
                >
                  审批授权
                </button>
              )}
            </div>
            {g.status === 'ACTIVE' &&
              g.subjectId === actor &&
              g.purpose === 'LOG' &&
              modules.includes('logs') && <ResourceLogs url={path + '/logs'} targets={g.targets} />}
            {g.status === 'ACTIVE' && g.subjectId === actor && g.purpose === 'CONTROL' && (
              <GrantControl g={g} url={path} />
            )}
            {g.status === 'ACTIVE' &&
              g.subjectId === actor &&
              g.purpose === 'READ' &&
              !!g.fields?.length && <GrantReading url={path} />}
            {g.status === 'ACTIVE' &&
              g.subjectId === actor &&
              modules.includes('events') &&
              g.capability.id &&
              (g.purpose === 'SUBSCRIBE' ? (
                <>
                  {modules.includes('telemetry') && !!g.fields?.length && (
                    <PropertyRules key={path} url={path + '/property-rules'} />
                  )}
                  <EventSubscriptions
                    url={path + '/event-subscriptions'}
                    canNotify={!!users && modules.includes('notifications')}
                  />
                </>
              ) : g.purpose === 'READ' ? (
                <EventTimeline url={path + '/events'} />
              ) : null)}
          </article>
        );
      })}
    </>
  );
}

export function ProjectGrants({
  projects,
  actor,
  users,
}: {
  projects: Resource[];
  actor: string;
  users?: ManagedUser[];
}) {
  const [selected, setSelected] = useState('');
  const project = projects.find((p) => p.id === selected)?.id ?? projects[0]?.id;
  return (
    <Section title="项目资源授权" body="regular" subtitle="读取、订阅、查看日志和执行分别授权。">
      <div className="project-grant-card">
        {project ? (
          <>
            <Field label="授权项目">
              <select value={project} onChange={(e) => setSelected(e.target.value)}>
                {projects.map((p) => (
                  <option key={p.id} value={p.id}>
                    {p.name}
                  </option>
                ))}
              </select>
            </Field>
            <GrantList key={project} project={project} users={users} actor={actor} />
          </>
        ) : (
          <p>暂无可用项目。</p>
        )}
      </div>
    </Section>
  );
}
export function GrantManager({ users, issuer }: { users: ManagedUser[]; issuer: string }) {
  const catalog = useResource<ResourceCatalog>('/access/catalog');
  if (catalog.loading) return <Loading />;
  if (!catalog.data) return <ErrorBanner error={catalog.error} retry={catalog.reload} />;
  return <ProjectGrants users={users} actor={issuer} projects={catalog.data.projects} />;
}
