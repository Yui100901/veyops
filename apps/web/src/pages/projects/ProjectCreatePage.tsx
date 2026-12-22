import { useCallback, useEffect, useState, type FormEvent } from 'react';
import { ArrowLeft } from 'lucide-react';
import {
  message,
  navigate,
  post,
  useResource,
  useRouteBlocker,
  type RouteTransition,
} from '../../api';
import { Confirm, ErrorBanner, Field, Form, PageHeader } from '../../components';
import type { Project, User } from '../../models';
import { workspaceBackLink, workspaceOrigin } from '../../workspace-navigation';
import { projectGraphPath, projectEntryPath } from './project-workspace-route';
import {
  emptyProjectInitialResources,
  ProjectInitialResources,
  projectInitialResourcesPayload,
  type ProjectInitialResourcesValue,
} from './ProjectInitialResources';
import { ProjectBasicsFields, projectBasicsValues } from './settings/ProjectConfiguration';
import './project-create.css';

export default function ProjectCreatePage({ user, search }: { user: User; search?: string }) {
  const [resources, setResources] = useState(emptyProjectInitialResources);
  const modules = useResource<{ enabled: string[] }>('/modules');
  const installed = modules.data?.enabled;
  const hasFlows = installed?.includes('flows');
  const hasDelivery = installed?.includes('delivery');
  const [selection, setCanvas] = useState('');
  const canvas = selection || (hasDelivery ? 'starter' : hasFlows ? 'flows' : 'resources');
  const workspace = {
    flows: !['resources', 'delivery'].includes(canvas),
    delivery: !['resources', 'flows'].includes(canvas),
  };
  const [dirty, setDirty] = useState(false);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState('');
  const [createdId, setCreatedId] = useState<string>();
  const [leaving, setLeaving] = useState<RouteTransition | null>(null);
  const canCreate = user.role !== 'VIEWER';
  const origin = workspaceOrigin('projects', search);
  const back = workspaceBackLink(origin);
  const destination =
    createdId &&
    (!workspace.flows
      ? projectEntryPath(createdId, 'overview', origin)
      : projectGraphPath(createdId, {
          ...origin,
          pane: 'draft',
          quick: canvas === 'quick' ? 'deploy' : undefined,
        }));
  const block = useCallback(
    (transition: RouteTransition | null) => {
      if (busy) transition?.cancel();
      else setLeaving(transition);
    },
    [busy],
  );
  useRouteBlocker(canCreate && !createdId && (dirty || busy), block);
  useEffect(() => {
    if (destination) navigate(destination);
  }, [destination]);

  function changeResources(next: ProjectInitialResourcesValue) {
    setDirty(true);
    setResources(next);
  }

  async function create(event: FormEvent<HTMLFormElement>) {
    event.preventDefault();
    if (!installed || !canCreate || busy || createdId) return;
    const basics = projectBasicsValues(new FormData(event.currentTarget));
    if (!basics.name) {
      setError('请输入项目名称。');
      event.currentTarget.querySelector<HTMLInputElement>('input[name="name"]')?.focus();
      return;
    }
    setBusy(true);
    setError('');
    try {
      const saved = await post<Project>('/projects', {
        ...basics,
        workspace,
        ...(workspace.flows && canvas !== 'starter' && { initialCanvas: 'EMPTY' }),
        ...(workspace.delivery && projectInitialResourcesPayload(resources)),
      });
      setCreatedId(saved.id);
    } catch (cause) {
      setError(message(cause));
    } finally {
      setBusy(false);
    }
  }

  return (
    <div className="workbench-stack project-create-page">
      <PageHeader
        title="新建项目"
        description=""
        action={
          <a
            className="button secondary"
            href={'#' + back.path}
            onClick={(event) => {
              if (busy) event.preventDefault();
            }}
          >
            <ArrowLeft size={16} aria-hidden="true" /> 返回项目发布
          </a>
        }
      />
      {canCreate ? (
        <section className="panel project-create-panel">
          <Form
            onSubmit={create}
            busy={busy || !installed || Boolean(createdId)}
            submit="创建项目"
            error={error}
            onCancel={() => navigate(back.path)}
          >
            <ErrorBanner error={modules.error} retry={modules.reload} />
            <fieldset
              className="project-create-basics"
              disabled={busy}
              onChange={() => setDirty(true)}
            >
              <legend>基本信息</legend>
              <ProjectBasicsFields autoFocus />
            </fieldset>
            <Field
              label="初始执行图与项目功能"
              hint={
                canvas === 'quick'
                  ? '创建空白画布，再预览并追加可编辑的项目部署模板。取消后保留空白画布。'
                  : canvas === 'resources'
                    ? '先管理资源、权限和变量，可在概览中按需启用其他功能。'
                    : undefined
              }
            >
              <select
                disabled={busy}
                value={canvas}
                onChange={(e) => {
                  setCanvas(e.target.value);
                  setDirty(true);
                }}
              >
                {hasDelivery && (
                  <>
                    <option value="starter">保留初始示例</option>
                    <option value="quick">快速创建部署草稿</option>
                    <option value="empty">空白画布</option>
                    <option value="delivery">仅交付配置，暂不开启执行链</option>
                  </>
                )}
                {hasFlows && <option value="flows">仅执行链 · 空白画布</option>}
                <option value="resources">仅引用资源</option>
              </select>
            </Field>
            {workspace.delivery && (
              <ProjectInitialResources
                value={resources}
                onChange={changeResources}
                user={user}
                disabled={busy}
              />
            )}
          </Form>
        </section>
      ) : (
        <ErrorBanner error="仅管理员和运维人员可以创建项目。" />
      )}
      {leaving && (
        <Confirm
          title="放弃创建项目？"
          description="离开后，本次填写的项目和资源信息会丢失。"
          label="放弃并离开"
          destructive
          onClose={() => {
            leaving.cancel();
            setLeaving(null);
          }}
          onConfirm={() => {
            leaving.proceed();
            setLeaving(null);
          }}
        />
      )}
    </div>
  );
}
