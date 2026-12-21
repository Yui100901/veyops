import { useCallback, useEffect, useState, type FormEvent } from 'react';
import { ArrowLeft } from 'lucide-react';
import { message, navigate, post, useRouteBlocker, type RouteTransition } from '../../api';
import { Confirm, ErrorBanner, Field, Form, PageHeader } from '../../components';
import type { Project, User } from '../../models';
import { workspaceBackLink, workspaceOrigin } from '../../workspace-navigation';
import { projectGraphPath } from './project-workspace-route';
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
  const [canvas, setCanvas] = useState('starter');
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
    projectGraphPath(createdId, {
      ...origin,
      pane: 'draft',
      quick: canvas === 'quick' ? 'deploy' : undefined,
    });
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
    if (!canCreate || busy || createdId) return;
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
        ...(canvas !== 'starter' && { initialCanvas: 'EMPTY' }),
        ...projectInitialResourcesPayload(resources),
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
            busy={busy || Boolean(createdId)}
            submit="创建项目"
            error={error}
            onCancel={() => navigate(back.path)}
          >
            <fieldset
              className="project-create-basics"
              disabled={busy}
              onChange={() => setDirty(true)}
            >
              <legend>基本信息</legend>
              <ProjectBasicsFields autoFocus />
            </fieldset>
            <Field
              label="初始执行图"
              hint={
                canvas === 'quick'
                  ? '创建空白画布，再预览并追加可编辑的项目部署模板。取消后保留空白画布。'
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
                <option value="starter">保留初始示例</option>
                <option value="quick">快速创建部署草稿</option>
                <option value="empty">空白画布</option>
              </select>
            </Field>
            <ProjectInitialResources
              value={resources}
              onChange={changeResources}
              user={user}
              disabled={busy}
            />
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
