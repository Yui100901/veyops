import { Field } from '../../components';
import { formatTime } from '../../api';
import {
  effectiveNodeType,
  graphNodeTypeLabel,
  type GraphNode,
  type GraphCanvas,
  type QueryGrant,
  type ResourceQuery,
  type ResourceSignal,
} from './execution-graph-definition';
import { graphWorkbenchPath } from './graph-workbench-context';
import { stepOf, useStepCatalog } from './StepProvider';
import { upstream } from './RuntimeReads';

type Props = {
  node: GraphNode;
  canvas?: GraphCanvas;
  patch?: (change: Partial<GraphNode>) => void;
};
const metricField = (type: string) => type === 'integer' || type === 'number';
const kindLabel = (type: string) =>
  metricField(type) ? '数值' : type === 'boolean' ? '开关' : '文本';

export function ObservationSettings(props: Props) {
  const catalog = useStepCatalog().data;
  if (stepOf(catalog, props.node)?.editor === 'SIGNAL') return <SignalFields {...props} />;
  return <QueryFields {...props} />;
}

function QueryFields({ node, patch }: Props) {
  const kind = effectiveNodeType(node),
    logs = kind === 'QUERY_LOGS',
    metric = kind === 'QUERY_METRIC';
  const cfg = node.resourceQuery;
  const fields = (g: QueryGrant) => g.fields.filter((f) => !metric || metricField(f.type));
  const catalog = useStepCatalog().data;
  const roles = (catalog?.sceneRoles ?? []).filter(
    (r) => r.kind === 'NODE' && r.max === 1 && r.operations.includes(logs ? 'LOG' : 'READ'),
  );
  const role = roles.find((r) => r.id === cfg?.roleId);
  const grants = (catalog?.queryGrants ?? []).filter((g) =>
    logs ? g.purpose === 'LOG' : g.purpose === 'READ' && fields(g).length,
  );
  const grant = grants.find((g) => g.grantId === cfg?.grantId);
  const change = (p: Partial<ResourceQuery>) => cfg && patch?.({ resourceQuery: { ...cfg, ...p } });
  function choose(id: string) {
    const g = grants.find((item) => item.grantId === id);
    const role = roles.find((r) => 'role:' + r.id === id);
    if (role) {
      patch?.({
        resourceQuery: {
          roleId: role.id,
          field: logs
            ? undefined
            : Object.entries(role.outputs ?? {}).find(([, t]) => !metric || metricField(t))?.[0],
          ...((metric || logs) && { windowSeconds: 300, limit: 50 }),
          ...(metric && { aggregate: 'AVG' }),
          ...(logs && { level: 'ERROR' }),
        },
      });
      return;
    }
    patch?.({
      resourceQuery: g
        ? {
            grantId: g.grantId,
            nodeId: g.nodes[0].id,
            field: logs ? undefined : fields(g)[0].key,
            ...(metric || logs ? { windowSeconds: 300, limit: 50 } : {}),
            ...(metric ? ({ aggregate: 'AVG' } as const) : {}),
            ...(logs ? { level: 'ERROR' } : {}),
          }
        : undefined,
    });
  }
  return (
    <fieldset disabled={!patch} className="graph-fields" data-graph-node-field="resourceQuery">
      <legend>{graphNodeTypeLabel(node)}</legend>
      <Field label="查询授权">
        <select
          value={cfg?.roleId ? 'role:' + cfg.roleId : (cfg?.grantId ?? '')}
          onChange={(e) => choose(e.target.value)}
        >
          <option value="">选择资源和能力</option>
          {roles.map((r) => (
            <option value={'role:' + r.id} key={r.id}>
              角色 · {r.name}
            </option>
          ))}
          {cfg && !grant && !role && (
            <option value={cfg.roleId ? 'role:' + cfg.roleId : cfg.grantId}>原授权已失效</option>
          )}
          {grants.map((g) => (
            <option value={g.grantId} key={g.grantId}>
              {g.name} · {g.capability.id} v{g.capability.version}
            </option>
          ))}
        </select>
      </Field>
      {!grants.length && !roles.length && (
        <p className="field-note">请先为当前账号授予本项目的{logs ? '日志' : '属性读取'}权限。</p>
      )}
      {(grant || role) && cfg && (
        <>
          {grant && (
            <Field label="来源节点">
              <select value={cfg.nodeId} onChange={(e) => change({ nodeId: e.target.value })}>
                {grant.nodes.map((n) => (
                  <option key={n.id} value={n.id}>
                    {n.name}
                  </option>
                ))}
              </select>
            </Field>
          )}
          {!logs && (
            <Field label="属性字段">
              <select value={cfg.field} onChange={(e) => change({ field: e.target.value })}>
                {(grant
                  ? fields(grant)
                  : Object.entries(role?.outputs ?? {})
                      .filter(([, t]) => !metric || metricField(t))
                      .map(([key, type]) => ({ key, type, label: key, unit: '' }))
                ).map((f) => (
                  <option key={f.key} value={f.key}>
                    {f.label} · {kindLabel(f.type)} {f.unit}
                  </option>
                ))}
              </select>
            </Field>
          )}
          {logs && (
            <>
              <Field label="日志级别">
                <select
                  value={cfg.level ?? ''}
                  onChange={(e) => change({ level: e.target.value || undefined })}
                >
                  <option value="">全部级别</option>
                  {['TRACE', 'DEBUG', 'INFO', 'WARN', 'ERROR', 'FATAL'].map((v) => (
                    <option key={v}>{v}</option>
                  ))}
                </select>
              </Field>
              <Field label="包含文本">
                <input
                  maxLength={80}
                  value={cfg.contains ?? ''}
                  placeholder="按字面匹配，可留空"
                  onChange={(e) => change({ contains: e.target.value || undefined })}
                />
              </Field>
            </>
          )}
          {metric && (
            <Field label="统计方式">
              <select
                value={cfg.aggregate}
                onChange={(e) =>
                  change({ aggregate: e.target.value as ResourceQuery['aggregate'] })
                }
              >
                <option value="AVG">平均值</option>
                <option value="MIN">最小值</option>
                <option value="MAX">最大值</option>
                <option value="LAST">最新值</option>
              </select>
            </Field>
          )}
          {logs || metric ? (
            <>
              <Field label="最近多少秒">
                <input
                  type="number"
                  min={1}
                  max={86400}
                  value={cfg.windowSeconds || ''}
                  onChange={(e) => change({ windowSeconds: Number(e.target.value) })}
                />
              </Field>
              <Field label="最多取最近几条">
                <input
                  type="number"
                  min={1}
                  max={100}
                  value={cfg.limit || ''}
                  onChange={(e) => change({ limit: Number(e.target.value) })}
                />
              </Field>
            </>
          ) : (
            <Field label="最大数据年龄（秒）">
              <input
                type="number"
                min={1}
                max={86400}
                value={cfg.maxAgeSeconds ?? ''}
                placeholder="留空沿用属性采样周期"
                onChange={(e) =>
                  change({ maxAgeSeconds: e.target.value ? Number(e.target.value) : undefined })
                }
              />
            </Field>
          )}
          <p className="field-note">
            {logs
              ? '输出限定条数内的命中数，正文留在日志页。'
              : '在条件步骤中选择数值或普通属性结果，可按数据质量分流。'}
          </p>
        </>
      )}
    </fieldset>
  );
}

function SignalFields({ node, canvas, patch }: Props) {
  const catalog = useStepCatalog().data;
  const queries = (canvas ? upstream(canvas, node) : []).filter(
    (n) => stepOf(catalog, n)?.editor === 'QUERY',
  );
  const cfg = node.resourceSignal;
  const query = queries.find((n) => n.id === cfg?.queryId)?.resourceQuery;
  const grant = catalog?.queryGrants?.find((g) => g.grantId === query?.grantId);
  const recipients = (grant?.audience ?? [])
    .filter(
      (p) =>
        query &&
        query.nodeId &&
        p.nodes.includes(query.nodeId) &&
        (!query.field || p.fields?.includes(query.field)),
    )
    .filter((p, i, all) => all.findIndex((a) => a.id === p.id) === i);
  const selection = cfg?.recipientIds ?? recipients.slice(0, 1).map((p) => p.id);
  const change = (p: Partial<ResourceSignal>) =>
    patch?.({ resourceSignal: { title: node.name, ruleKey: 'alert', queryId: '', ...cfg, ...p } });
  return (
    <fieldset disabled={!patch} className="graph-fields" data-graph-node-field="resourceSignal">
      <legend>{graphNodeTypeLabel(node)}</legend>
      <Field label="上游查询证据">
        <select
          value={cfg?.queryId ?? ''}
          onChange={(e) => change({ queryId: e.target.value, recipientIds: undefined })}
        >
          <option value="">选择已连接的查询步骤</option>
          {queries.map((n) => (
            <option key={n.id} value={n.id}>
              {n.name}
            </option>
          ))}
        </select>
      </Field>
      <Field label="规则键">
        <input
          value={cfg?.ruleKey ?? ''}
          maxLength={64}
          placeholder="例如 roomTemp"
          onChange={(e) => change({ ruleKey: e.target.value })}
        />
      </Field>
      <Field label="站内标题">
        <input
          maxLength={100}
          value={cfg?.title ?? node.name}
          onChange={(e) => change({ title: e.target.value })}
        />
      </Field>
      {recipients.length > 0 && (
        <fieldset>
          <legend>站内接收人</legend>
          {recipients.map((p) => (
            <label key={p.id}>
              <input
                type="checkbox"
                checked={selection.includes(p.id)}
                disabled={
                  (selection.length === 1 && selection.includes(p.id)) ||
                  (selection.length >= 10 && !selection.includes(p.id))
                }
                onChange={(e) =>
                  change({
                    recipientIds: e.target.checked
                      ? [...selection, p.id]
                      : selection.filter((i) => i !== p.id),
                  })
                }
              />
              {p.name}
            </label>
          ))}
        </fieldset>
      )}
      {selection.some((id) => !recipients.some((p) => p.id === id)) && (
        <p role="alert">部分接收人已无权查看，请重新选择查询。</p>
      )}
      <p className="field-note">
        同一项目、节点、属性和规则键共用告警周期。重复证据或维护窗口内的通知会被抑制。只发送站内消息。
      </p>
    </fieldset>
  );
}

export type AlertCycle = {
  id: string;
  title: string;
  openedRun: string;
  openedNode: string;
  resolvedRun?: string;
  resolvedNode?: string;
  openedAt: number;
  resolvedAt?: number;
};
const quality: Record<string, string> = {
  GOOD: '有效',
  MISSING: '缺测',
  STALE: '过期',
  FAILED: '读取失败',
};
const freshness: Record<string, string> = {
  FRESH: '新鲜',
  STALE: '已过期',
  NEVER: '尚未采集',
  UNKNOWN: '未知',
};

export function ObservationReceipt({
  projectId,
  run,
  output,
  alert,
}: {
  projectId: string;
  run: string;
  output: Record<string, unknown>;
  alert?: AlertCycle;
}) {
  const path = (id: string, node?: string) =>
    '#' + graphWorkbenchPath(projectId, { pane: 'history', run: id, node });
  if (output.queryAt) {
    const v = output.number ?? output.text ?? output.boolean;
    const matches = output.matches as
      { id: string; level: string; observedAt: number }[] | undefined;
    return (
      <section className="graph-field-card" aria-label="查询证据">
        <strong>
          查询证据 · {quality[String(output.quality)]} · {freshness[String(output.freshness)]}
        </strong>
        <p>
          {v === undefined ? '无可用值' : String(v) + ' ' + String(output.unit ?? '')} ·{' '}
          {output.observedAt
            ? '采集于 ' + formatTime(Number(output.observedAt))
            : '查询于 ' + formatTime(Number(output.queryAt))}
        </p>
        {!!output.from && (
          <p>
            查询窗口 {formatTime(Number(output.from))} 至 {formatTime(Number(output.queryAt))} ·
            最多 {String(output.limit)} 条
          </p>
        )}
        {!!matches?.length && (
          <details>
            <summary>命中记录</summary>
            {matches.map((m) => (
              <p key={m.id}>
                {formatTime(m.observedAt)} · {m.level} · {m.id}
              </p>
            ))}
          </details>
        )}
        <a
          className="text-link"
          href={'#/nodes?nodeId=' + encodeURIComponent(String(output.nodeId))}
        >
          查看来源节点
        </a>
      </section>
    );
  }
  return (
    <section className="graph-field-card" aria-label="告警与通知">
      {alert && (
        <>
          <strong>
            {alert.title} · {alert.resolvedAt ? '已恢复' : '告警中'}
          </strong>
          <p>告警编号 {alert.id}</p>
          <p>
            <a className="text-link" href={path(alert.openedRun, alert.openedNode)}>
              首次告警 · {formatTime(alert.openedAt)}
            </a>
          </p>
          {alert.resolvedRun && alert.resolvedAt && (
            <p>
              <a className="text-link" href={path(alert.resolvedRun, alert.resolvedNode)}>
                恢复记录 · {formatTime(alert.resolvedAt)}
              </a>
            </p>
          )}
        </>
      )}
      <p>
        已通知 {String(output.delivered)} 人 ·{' '}
        <a className="text-link" href={path(run, String(output.queryId))}>
          查看查询证据
        </a>
      </p>
    </section>
  );
}
