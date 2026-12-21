import { useResource } from '../../../api';
import { ErrorBanner } from '../../../components';
import type { ProjectDetail } from '../../../models';
import { useProjectArtifactDefinitions } from '../../projects/delivery/ArtifactDefinitionPicker';
import type {
  StoredVariable,
  VariableSnapshot,
} from '../../projects/environments/EnvironmentVariables';
import {
  projectScriptVariables,
  ScriptVariableReference,
  ScriptVariableTable,
  type ScriptVariableRow,
} from '../../projects/environments/ScriptVariableReference';
import type { GraphNode } from '../execution-graph-definition';
import {
  legacySimplifiedArtifactVariable,
  simplifiedArtifactSourceLabels,
  simplifiedEnvironmentEntries,
} from '../simplified-flow';

import { useEnvironmentSetVariables } from '../../projects/environments/useEnvironmentSetVariables';

export function ExecutionGraphVariableReference({
  project,
  start,
}: {
  project: ProjectDetail;
  start?: GraphNode;
}) {
  return (
    <ScriptVariableReference title={start ? `脚本变量参考 · ${start.name}` : '项目脚本变量参考'}>
      <ExecutionGraphVariableList project={project} start={start} />
    </ScriptVariableReference>
  );
}

function ExecutionGraphVariableList({
  project,
  start: startNode,
}: {
  project: ProjectDetail;
  start?: GraphNode;
}) {
  const start = startNode?.start;
  const projectPath = `/projects/${encodeURIComponent(project.id)}`;
  const commonVariables = useResource<VariableSnapshot>(`${projectPath}/variables`);
  const entries = simplifiedEnvironmentEntries(start);
  const setKey = [
    ...new Set(
      entries.flatMap((entry) =>
        entry.kind === 'SET' && entry.environmentSetId ? [entry.environmentSetId] : [],
      ),
    ),
  ]
    .sort()
    .join(',');
  const sets = useEnvironmentSetVariables(projectPath, setKey);
  const definitions = useProjectArtifactDefinitions(project.id, Boolean(start?.artifacts?.length));

  const fixed = projectScriptVariables(project);
  const service = project.services.find(({ id }) => id === start?.release?.serviceId);
  if (service)
    fixed.push(
      { name: 'VEYOPS_SERVICE_SLUG', value: service.slug, source: `关联服务 · ${service.name}` },
      { name: 'VEYOPS_SERVICE_ID', value: service.id, source: `关联服务 · ${service.name}` },
      {
        name: 'VEYOPS_SERVICE_RUNTIME_NAME',
        value: service.runtimeName,
        source: `关联服务 · ${service.name}`,
        detail: '部署脚本与日志采集共用的固定运行名',
      },
    );
  if (startNode)
    fixed.push(
      { name: 'VEYOPS_FLOW_ID', value: startNode.id, source: '本次入口' },
      { name: 'VEYOPS_FLOW_NAME', value: startNode.name, source: '本次入口' },
      { name: 'VEYOPS_GRAPH_VERSION', detail: '本次采用的发布版本', source: '本次执行' },
      { name: 'VEYOPS_RUN_NUMBER', detail: '项目内序号，批量按服务器分配', source: '本次执行' },
      { name: 'VEYOPS_RUN_URL', detail: '站内相对链接，需运行查看权限', source: '本次执行' },
      { name: 'VEYOPS_ENVIRONMENT_ID', detail: '通过发布环境发起时提供', source: '授权范围' },
      { name: 'VEYOPS_TRIGGER_TYPE', detail: '手动为 MANUAL，自动取规则类型', source: '触发规则' },
      { name: 'VEYOPS_TRIGGERED_AT', detail: '自动触发时间，毫秒', source: '触发规则' },
      { name: 'VEYOPS_TRIGGER_EVENT_ID', detail: '已受理的触发事件编号', source: '触发规则' },
      { name: 'VEYOPS_UPSTREAM_RUN_ID', detail: '上游运行成功或结束时提供', source: '上游入口' },
      { name: 'VEYOPS_TRIGGER_REF', detail: '事件引用，可能不同于实际检出', source: '触发规则' },
      {
        name: 'VEYOPS_TRIGGER_COMMIT_SHA',
        detail: '事件指向的提交，独立于实际检出',
        source: '触发规则',
      },
      { name: 'VEYOPS_RUN_ID', detail: '本次执行 ID', source: '命令工作区' },
      { name: 'VEYOPS_WORKSPACE', detail: '目标服务器上的工作区绝对路径', source: '命令工作区' },
      { name: 'VEYOPS_IMAGE_TAG', detail: 'run-<执行 ID>', source: '本次执行' },
    );
  const firstSource = start?.sources?.[0];
  const firstRepository = project.repositories.find(({ id }) => id === firstSource?.repositoryId);
  if (firstRepository) {
    const ref = firstSource?.ref;
    const commit =
      ref?.kind === 'COMMIT' && /^(?:[0-9a-f]{40}|[0-9a-f]{64})$/i.test(ref.value)
        ? ref.value.toLowerCase()
        : undefined;
    const source = `首个源码 · ${firstRepository.name}`;
    const refDescription = ref?.value || firstRepository.defaultBranch || '仓库默认分支';
    fixed.push({
      name: 'VEYOPS_GIT_COMMIT_SHA',
      source,
      value: commit,
      detail: commit === undefined ? `运行时解析实际提交（${refDescription}）` : undefined,
    });
  }
  if (firstRepository || start?.workspaceRebuild) {
    const source = '首项源码或历史目录';
    if (!firstRepository)
      fixed.push({ name: 'VEYOPS_GIT_COMMIT_SHA', source, detail: '归档中记录的首项实际提交' });
    fixed.push(
      { name: 'VEYOPS_GIT_REF', source, detail: '实际完整引用或固定提交' },
      { name: 'VEYOPS_GIT_BRANCH', source, detail: '仅分支检出时提供' },
      { name: 'VEYOPS_GIT_TAG', source, detail: '仅标签检出时提供' },
    );
    start?.sources?.forEach((entry, index) => {
      const source =
        '源码 ' +
        (index + 1) +
        ' · ' +
        (project.repositories.find((r) => r.id === entry.repositoryId)?.name ?? entry.id);
      for (const [suffix, detail] of Object.entries({
        COMMIT_SHA: '实际提交',
        REF: '实际引用',
        DIRECTORY: '工作区相对目录',
        REPOSITORY_ID: '仓库 ID',
      })) {
        fixed.push({ name: 'VEYOPS_GIT_' + (index + 1) + '_' + suffix, source, detail });
      }
    });
  }
  const artifacts = new Map(definitions.data?.map((definition) => [definition.id, definition]));
  for (const input of start?.artifacts ?? []) {
    const definition = artifacts.get(input.artifactDefinitionId);
    if (!definition) continue;
    const origin = input.source ?? 'CURRENT';
    const row = {
      name: definition.environmentVariable,
      source: `${definition.name} · ${simplifiedArtifactSourceLabels[origin]}`,
      detail:
        definition.kind === 'DOCKER_IMAGE' ? '运行时的本地镜像引用' : '运行时的文件或目录绝对路径',
      value:
        definition.kind !== 'DOCKER_IMAGE' && origin === 'CURRENT' && definition.relativePath
          ? definition.relativePath === '.'
            ? '$VEYOPS_WORKSPACE'
            : `$VEYOPS_WORKSPACE/${definition.relativePath}`
          : undefined,
    };
    fixed.push(row);
    const alias = input.key && legacySimplifiedArtifactVariable(input.key);
    if (alias && alias !== row.name) fixed.push({ ...row, name: alias });
  }

  const variables = new Map<string, ScriptVariableRow>();
  function addVariable(
    key: string,
    value: string | null | undefined,
    sensitive: boolean,
    source: string,
  ) {
    if (!/^[A-Za-z_][A-Za-z0-9_]*$/.test(key) || /^VEYOPS_/i.test(key)) return;
    variables.set(key, {
      name: key,
      value: sensitive ? undefined : (value ?? ''),
      source,
      detail: sensitive ? '敏感值已隐藏' : undefined,
    });
  }
  function addConfiguredVariables(rows: StoredVariable[], source: string) {
    for (const row of rows) addVariable(row.key, row.value, row.isSecret, source);
  }
  function indicatePossibleOverride(message: string) {
    for (const row of variables.values())
      row.detail = [row.detail, message].filter(Boolean).join(' · ');
  }
  addConfiguredVariables(commonVariables.data?.variables ?? [], '项目公共变量');
  for (const entry of entries) {
    if (entry.kind === 'VARIABLE') {
      addVariable(entry.key, entry.value, Boolean(entry.credentialId), '开始节点');
    } else if (entry.kind === 'FILE' && entry.path && start?.environmentEntries !== undefined) {
      indicatePossibleOverride(`运行时可能被 ${entry.path} 覆盖`);
    } else if (entry.kind === 'SET' && entry.environmentSetId) {
      const set = sets?.get(entry.environmentSetId);
      if (set) addConfiguredVariables(set.variables, `变量集合 · ${set.name}`);
      else indicatePossibleOverride('变量集合可能覆盖此值');
    }
  }
  for (const p of start?.parameters ?? [])
    if (p.key)
      variables.set(p.key, {
        name: p.key,
        source: '运行参数',
        detail: p.help || p.label || '预览时核对最终值',
      });
  const rows = new Map([...fixed, ...variables.values()].map((row) => [row.name, row]));
  const files = entries.flatMap((entry) =>
    entry.kind === 'FILE' && entry.path ? [entry.path] : [],
  );
  const loadingSets = Boolean(setKey && !sets);
  const missingSets = sets && [...sets.values()].some((set) => !set);
  return (
    <>
      <ScriptVariableTable rows={[...rows.values()]} />
      {files.length > 0 && (
        <p className="field-note">
          运行时从 {files.join('、')} 加载变量。
          {start?.environmentEntries !== undefined && '后加载的同名变量覆盖前面的值。'}
        </p>
      )}
      {(commonVariables.loading ||
        loadingSets ||
        (start?.artifacts?.length && definitions.loading)) && (
        <p className="field-note">正在读取配置的变量…</p>
      )}
      {missingSets && <p className="field-note">部分变量集合不可读取，请核对开始节点配置。</p>}
      <ErrorBanner error={commonVariables.error} retry={commonVariables.reload} />
      <ErrorBanner error={definitions.error} retry={definitions.reload} />
    </>
  );
}
