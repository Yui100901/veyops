import { useState, type FormEvent } from 'react';
import { message } from '../../../api';
import { ErrorBanner, Field } from '../../../components';
import type { ProjectDetail } from '../../../models';
import { BatchTargetPicker, useBatchTargetResources } from '../../operations/CompactTargetPicker';
import {
  artifactDefinitionAvailableForService,
  artifactDefinitionLabel,
  useProjectArtifactDefinitions,
} from '../../projects/delivery/ArtifactDefinitionPicker';
import { simplifiedSourceDirectory, type SimplifiedGitRef } from '../simplified-flow';
import { GraphFieldValue } from './ExecutionGraphFields';

export interface FirstReleaseInput {
  repositoryId?: string;
  serviceId?: string;
  artifactDefinitionId?: string;
  wholeWorkspace?: boolean;
  ref?: SimplifiedGitRef;
  serverIds?: string[];
  buildCommand?: string;
  deployCommand?: string;
  dockerfilePath?: string;
}

export function FirstReleaseSettings({
  project,
  disabled,
  save,
}: {
  project: ProjectDetail;
  disabled: boolean;
  save: (input: FirstReleaseInput) => Promise<void>;
}) {
  const definitions = useProjectArtifactDefinitions(project.id);
  const [repo, setRepo] = useState(
    project.repositories.length === 1 ? project.repositories[0]!.id : '',
  );
  const [service, setService] = useState(
    project.services.length === 1 ? project.services[0]!.id : '',
  );
  const [chosen, setChosen] = useState<string>();
  const [ref, setRef] = useState<SimplifiedGitRef>();
  const [fixed, setFixed] = useState(false);
  const targets = useBatchTargetResources(fixed);
  const [servers, setServers] = useState<string[]>([]);
  const [build, setBuild] = useState('');
  const [deploy, setDeploy] = useState('');
  const [dockerfile, setDockerfile] = useState<string>();
  const [useDockerfile, setUseDockerfile] = useState(true);
  const [error, setError] = useState('');
  const eligible = (definitions.data ?? []).filter((d) =>
    artifactDefinitionAvailableForService(d, service),
  );
  const artifact = chosen ?? (eligible.length === 1 ? eligible[0]!.id : '');
  const selected = eligible.find((d) => d.id === artifact);
  const source = project.repositories.find((r) => r.id === repo);
  const directory = source && simplifiedSourceDirectory(source.cloneUrl);
  const file = dockerfile ?? (directory ? directory + '/Dockerfile' : 'Dockerfile');
  async function submit(event: FormEvent) {
    event.preventDefault();
    setError('');
    try {
      await save({
        repositoryId: repo || undefined,
        serviceId: service || undefined,
        ref,
        ...(artifact === 'new-workspace'
          ? { wholeWorkspace: true }
          : { artifactDefinitionId: selected?.id }),
        ...(fixed && { serverIds: servers }),
        buildCommand: build || undefined,
        deployCommand: deploy || undefined,
        ...(selected?.kind === 'DOCKER_IMAGE' && useDockerfile && { dockerfilePath: file }),
      });
    } catch (cause) {
      setError(message(cause));
    }
  }
  return (
    <details className="graph-field-card" open>
      <summary>首发配置</summary>
      <form onSubmit={submit} className="form-body">
        <fieldset disabled={disabled || definitions.loading} className="graph-fields">
          <div className="graph-field-pair">
            <Field label="项目仓库">
              <select
                value={repo}
                onChange={(e) => {
                  setRepo(e.target.value);
                  setRef(undefined);
                }}
              >
                <option value="">稍后设置</option>
                {project.repositories.map((r) => (
                  <option key={r.id} value={r.id}>
                    {r.name}
                  </option>
                ))}
              </select>
            </Field>
            {repo && (
              <GraphFieldValue
                project={project}
                field={{
                  id: 'first-release-ref',
                  name: 'Git 版本',
                  type: 'GIT_REF',
                  required: false,
                }}
                scope={{ repositoryId: repo }}
                useRepositoryDefault
                value={ref}
                change={(v) => setRef(v as SimplifiedGitRef | undefined)}
              />
            )}
          </div>
          <div className="graph-field-pair">
            <Field label="关联服务">
              <select
                value={service}
                onChange={(e) => {
                  setService(e.target.value);
                  setChosen(undefined);
                }}
              >
                <option value="">稍后设置</option>
                {project.services.map((s) => (
                  <option key={s.id} value={s.id}>
                    {s.name}
                  </option>
                ))}
              </select>
            </Field>
            <Field label="主产物">
              <select value={artifact} onChange={(e) => setChosen(e.target.value)}>
                <option value="">稍后设置</option>
                {eligible.map((d) => (
                  <option key={d.id} value={d.id}>
                    {artifactDefinitionLabel(d)}
                  </option>
                ))}
                <option value="new-workspace">新建整个工作区产物（.）</option>
              </select>
            </Field>
          </div>
          {(artifact === 'new-workspace' || selected?.relativePath === '.') && (
            <p className="field-note">整工作区归档包含 Git 元数据、隐藏文件和环境配置。</p>
          )}
          {selected?.kind === 'DOCKER_IMAGE' && (
            <div className="graph-fields">
              <label className="checkbox-row">
                <input
                  type="checkbox"
                  checked={useDockerfile}
                  onChange={(e) => setUseDockerfile(e.target.checked)}
                />
                使用 Dockerfile 构建镜像
              </label>
              {useDockerfile && (
                <Field label="Dockerfile 相对工作区路径">
                  <input value={file} onChange={(e) => setDockerfile(e.target.value)} />
                </Field>
              )}
            </div>
          )}
          <div className="graph-field-pair">
            <Field label="执行服务器">
              <select
                value={fixed ? 'fixed' : 'runtime'}
                onChange={(e) => setFixed(e.target.value === 'fixed')}
              >
                <option value="runtime">运行时选择</option>
                <option value="fixed">固定服务器</option>
              </select>
            </Field>
            {fixed && (
              <BatchTargetPicker
                resources={targets}
                fixedServers
                maxServers={100}
                selection={{ serverIds: servers }}
                onChange={(v) => setServers(v.serverIds ?? [])}
              />
            )}
          </div>
          <div className="graph-field-pair">
            <Field label="构建命令">
              <textarea rows={3} value={build} onChange={(e) => setBuild(e.target.value)} />
            </Field>
            <Field label="部署命令">
              <textarea rows={3} value={deploy} onChange={(e) => setDeploy(e.target.value)} />
            </Field>
          </div>
          <p className="field-note">
            构建并部署和仅构建共用源码、构建命令，各自登记主产物。两个部署入口共用服务和部署命令。构建并部署使用本次产物，仅部署在启动时选择版本。
            {directory && (
              <>
                {' '}
                命令从工作区根目录执行，源码位于 <code>./{directory}/</code>。
              </>
            )}
          </p>
          <ErrorBanner error={definitions.error || error} />
          <div>
            <button
              type="submit"
              className="button primary"
              disabled={disabled || definitions.loading}
            >
              保存首发配置到草稿
            </button>
          </div>
        </fieldset>
      </form>
    </details>
  );
}
