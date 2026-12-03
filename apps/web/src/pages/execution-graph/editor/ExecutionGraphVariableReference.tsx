import { useEffect, useState } from 'react';
import { api, useResource } from '../../../api';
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

type EnvironmentSet = VariableSnapshot<number> & { name: string };

function useEnvironmentSetVariables(projectPath: string, setKey: string) {
  const [result, setResult] = useState<{
    key: string;
    sets: Map<string, EnvironmentSet | undefined>;
  }>();
  const key = `${projectPath}:${setKey}`;
  useEffect(() => {
    if (!setKey) return;
    const controller = new AbortController();
    const ids = setKey.split(',');
    void Promise.all(
      ids.map(async (id) => {
        try {
          const data = await api<EnvironmentSet>(
            `${projectPath}/environment-sets/${encodeURIComponent(id)}`,
            {
              signal: controller.signal,
            },
          );
          return [id, data] as const;
        } catch {
          return [id, undefined] as const;
        }
      }),
    ).then((entries) => {
      if (!controller.signal.aborted) setResult({ key, sets: new Map(entries) });
    });
    return () => controller.abort();
  }, [key, projectPath, setKey]);
  return result?.key === key ? result.sets : undefined;
}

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
      { name: 'VEYOPS_FLOW_RUN_ID', detail: '运行时生成的执行 ID', source: '本次执行' },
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
