import { ModuleContext } from '../../modules';
import { useContext, useEffect, useState } from 'react';
import { Plus } from 'lucide-react';
import { api, message } from '../../api';
import { DeleteIconButton, ErrorBanner, Field } from '../../components';
import { ResourceCreateLink } from '../../ResourceCreateLink';
import { deliveryPath } from '../delivery/delivery-route';
import { projectCreationPath, projectResourcePath } from '../projects/project-workspace-route';

const labels = {
  PROJECT: '项目',
  SERVER: '服务器',
  REPOSITORY: '仓库',
  SERVICE: '服务',
  ARTIFACT_DEFINITION: '产物定义',
  ENVIRONMENT_SET: '变量集合',
  OPERATION_PLAN: '运维方案',
  TASK: '任务',
} as const;

export type AgentResource = { kind: keyof typeof labels; id: string; projectId?: string };
type Kind = AgentResource['kind'];
type Item = { id: string; name: string };
type Catalog = Item[] | { repositories: Item[]; services: Item[] };

function isProjectResource(kind: Kind) {
  return ['REPOSITORY', 'SERVICE', 'ARTIFACT_DEFINITION', 'ENVIRONMENT_SET'].includes(kind);
}

function catalogPath(kind: Kind, projectId?: string) {
  if (isProjectResource(kind) && !projectId) return '';
  switch (kind) {
    case 'PROJECT':
      return '/projects';
    case 'SERVER':
      return '/servers';
    case 'TASK':
      return '/tasks';
    case 'OPERATION_PLAN':
      return '/operation-plans';
    case 'ARTIFACT_DEFINITION':
      return '/projects/' + projectId + '/artifact-definitions';
    case 'ENVIRONMENT_SET':
      return '/projects/' + projectId + '/environment-sets';
    default:
      return '/projects/' + projectId;
  }
}

function items(catalog: Catalog | undefined, kind: Kind): Item[] {
  if (!catalog) return [];
  if (Array.isArray(catalog)) return catalog;
  return kind === 'REPOSITORY' ? catalog.repositories : catalog.services;
}

function createDestination(kind: Kind, projectId: string) {
  if (kind === 'PROJECT' || (isProjectResource(kind) && !projectId))
    return { href: '#' + projectCreationPath, label: '新建项目' };
  switch (kind) {
    case 'SERVER':
      return { href: '#/servers?new=server', label: '接入服务器', adminOnly: true };
    case 'OPERATION_PLAN':
      return { href: '#/operations/plans?new=plan', label: '新建运维方案' };
    case 'ARTIFACT_DEFINITION':
      return {
        href: '#' + deliveryPath(projectId, 'artifacts', { artifactForm: 'new' }),
        label: '新建产物',
      };
    case 'ENVIRONMENT_SET':
      return {
        href:
          '#' +
          projectResourcePath(projectId, { resource: 'environment-sets', environmentSetId: 'new' }),
        label: '新建变量集合',
      };
    case 'REPOSITORY':
    case 'SERVICE':
      return {
        href:
          '#' +
          projectResourcePath(projectId, {
            resource: kind === 'REPOSITORY' ? 'repositories' : 'services',
            panel: 'new',
          }),
        label: '添加' + labels[kind],
      };
  }
}

export function AgentResources({
  resources,
  change,
  disabled,
}: {
  resources: AgentResource[];
  change: (resources: AgentResource[]) => void;
  disabled: boolean;
}) {
  const [open, setOpen] = useState(false);
  const plan = useContext(ModuleContext);
  const choices = (Object.keys(labels) as Kind[]).filter(
    (k) => !plan || plan.resourceKinds.includes(k),
  );
  const [kind, setKind] = useState<Kind>(choices[0] ?? 'TASK');
  const [projectId, setProject] = useState('');
  const [itemId, setItem] = useState('');
  const [catalogs, setCatalogs] = useState<Record<string, Catalog>>({});
  const [errors, setErrors] = useState<Record<string, string>>({});
  const [attempt, retry] = useState(0);
  const currentPath = catalogPath(kind, projectId);
  const destination = createDestination(kind, projectId);
  const paths = open
    ? [
        ...new Set(
          [
            currentPath,
            isProjectResource(kind) ? '/projects' : '',
            ...resources.map((r) => catalogPath(r.kind, r.projectId)),
          ].filter(Boolean),
        ),
      ]
        .sort()
        .join('\n')
    : '';

  useEffect(() => {
    if (!paths) return;
    let current = true;
    const controller = new AbortController();
    setErrors({});
    for (const path of paths.split('\n')) {
      void api<Catalog>(path, { signal: controller.signal })
        .then((result) => {
          if (current) setCatalogs((previous) => ({ ...previous, [path]: result }));
        })
        .catch((cause) => {
          if (current) setErrors((previous) => ({ ...previous, [path]: message(cause) }));
        });
    }
    return () => {
      current = false;
      controller.abort();
    };
  }, [attempt, paths]);

  const candidates = items(catalogs[currentPath], kind).filter(
    ({ id }) => !resources.some((r) => r.kind === kind && r.id === id),
  );
  const selectedId = candidates.some(({ id }) => id === itemId) ? itemId : '';
  return (
    <details className="agent-resources" onToggle={(e) => setOpen(e.currentTarget.open)}>
      <summary>关注资源（可选）{resources.length > 0 && <span>{resources.length}</span>}</summary>
      {open && (
        <fieldset disabled={disabled} className="agent-resources-body">
          {resources.length > 0 && (
            <ul className="agent-resource-chips">
              {resources.map((r) => {
                const list = items(catalogs[catalogPath(r.kind, r.projectId)], r.kind);
                const name = list.find(({ id }) => id === r.id)?.name ?? r.id.slice(0, 8);
                return (
                  <li key={r.kind + r.id}>
                    <span>
                      {labels[r.kind]} · {name}
                    </span>
                    <DeleteIconButton
                      label={'移除' + name}
                      onClick={() => change(resources.filter((v) => v !== r))}
                    />
                  </li>
                );
              })}
            </ul>
          )}
          <div className="agent-resource-fields">
            <Field label="资源类型">
              <select
                aria-label="资源类型"
                value={kind}
                onChange={(e) => {
                  setKind(e.target.value as Kind);
                  setItem('');
                }}
              >
                {choices.map((value) => (
                  <option key={value} value={value}>
                    {labels[value]}
                  </option>
                ))}
              </select>
            </Field>
            {isProjectResource(kind) && (
              <Field label="所属项目">
                <select
                  aria-label="所属项目"
                  value={projectId}
                  onChange={(e) => {
                    setProject(e.target.value);
                    setItem('');
                  }}
                >
                  <option value="">选择项目</option>
                  {items(catalogs['/projects'], 'PROJECT').map((item) => (
                    <option key={item.id} value={item.id}>
                      {item.name}
                    </option>
                  ))}
                </select>
              </Field>
            )}
            <Field label="关注对象">
              <select
                aria-label="关注对象"
                value={selectedId}
                onChange={(e) => setItem(e.target.value)}
                disabled={!currentPath || !catalogs[currentPath]}
              >
                <option value="">
                  {!currentPath
                    ? '先选择项目'
                    : !catalogs[currentPath] && !errors[currentPath]
                      ? '正在读取…'
                      : candidates.length
                        ? '选择资源'
                        : '暂无可添加项'}
                </option>
                {candidates.map((item) => (
                  <option key={item.id} value={item.id}>
                    {item.name}
                  </option>
                ))}
              </select>
            </Field>
          </div>
          <ErrorBanner
            error={errors[currentPath] || (isProjectResource(kind) && errors['/projects']) || ''}
            retry={() => retry((n) => n + 1)}
          />
          <div className="heading-actions">
            <button
              type="button"
              className="button secondary small add-action"
              disabled={!selectedId || resources.length >= 20}
              onClick={() => {
                change([
                  ...resources,
                  { kind, id: selectedId, ...(isProjectResource(kind) && { projectId }) },
                ]);
                setItem('');
              }}
            >
              <Plus size={15} /> 添加资源
            </button>
            {destination && !disabled && (
              <ResourceCreateLink
                href={destination.href}
                adminOnly={destination.adminOnly}
                onReturn={() => retry((n) => n + 1)}
              >
                {destination.label}
              </ResourceCreateLink>
            )}
          </div>
        </fieldset>
      )}
    </details>
  );
}
