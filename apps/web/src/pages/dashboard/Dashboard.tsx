import { TaskTable } from '../operations/TaskTable';
import { ArrowRight, Box, FolderGit2, ListTodo, Server } from 'lucide-react';
import { formatTime, refreshResourceLists, useResource } from '../../api';
import {
  CardLink,
  ErrorBanner,
  Loading,
  PageHeader,
  RefreshButton,
  Section,
  Status,
} from '../../components';
import type { Dashboard, DashboardDeployment } from '../../models';
import type { MonitorActivity } from '../service-monitor/monitor-activity';
import { MonitorActivityPanels } from './MonitorActivityPanels';
import { useModule } from '../../modules';
import { ServicePortal } from './ServicePortal';

const healthNames: Record<string, string> = {
  HEALTHY: '健康检查通过',
  FAILED: '健康检查失败',
  UNKNOWN: '健康状态未知',
  NOT_CHECKED: '未执行健康检查',
};

function DeploymentTable({ rows }: { rows: DashboardDeployment[] }) {
  return (
    <div className="table-scroll">
      <table className="dashboard-deployment-table">
        <thead>
          <tr>
            <th scope="col">项目与服务</th>
            <th scope="col">部署目标</th>
            <th scope="col">部署状态</th>
            <th scope="col">时间</th>
          </tr>
        </thead>
        <tbody>
          {rows.map((row) => (
            <tr key={row.id}>
              <td>
                <a className="table-name" href={`#/tasks/${row.taskId}`}>
                  {row.serviceName}
                </a>
                <a className="text-link cell-sub" href={`#/projects/${row.projectId}`}>
                  {row.projectName}
                </a>
              </td>
              <td>
                {row.environmentName}
                <small className="cell-sub">{row.serverName}</small>
              </td>
              <td>
                <Status value={row.status} />
                <small className="cell-sub">
                  {healthNames[row.healthStatus ?? 'UNKNOWN'] ?? healthNames.UNKNOWN}
                </small>
              </td>
              <td className="muted">
                {formatTime(row.startedAt ?? row.createdAt)}
                {row.releaseVersion && (
                  <small className="cell-sub mono" title={row.releaseVersion}>
                    {row.releaseVersion.slice(0, 12)}
                  </small>
                )}
              </td>
            </tr>
          ))}
        </tbody>
      </table>
    </div>
  );
}

function DashboardSummary({ data, activity }: { data: Dashboard; activity?: MonitorActivity }) {
  const servers = useModule('servers'),
    projects = useModule('projects'),
    delivery = useModule('delivery');
  const stats = [
    {
      visible: servers,
      label: '服务器',
      value: data.servers.total,
      icon: Server,
      detail: `${data.servers.online} 台最近连接正常`,
      link: '/servers',
      color: 'teal',
    },
    {
      visible: projects,
      label: '项目',
      value: data.projects,
      icon: FolderGit2,
      detail: delivery ? '查看项目发布' : '查看项目',
      link: '/projects',
      color: 'blue',
    },
    {
      visible: delivery,
      label: '项目服务',
      value: data.services.total,
      icon: Box,
      detail: '查看项目服务',
      link: '/projects',
      color: 'teal',
    },
    {
      visible: true,
      label: '任务',
      value: data.totalTasks,
      icon: ListTodo,
      detail: `${data.activeTasks} 项待执行或处理中`,
      link: '/tasks',
      color: 'blue',
    },
  ];
  return (
    <>
      <div className="stats-grid">
        {stats
          .filter((s) => s.visible)
          .map((stat) => (
            <a className="stat-card" key={stat.label} href={`#${stat.link}`}>
              <div className="stat-top">
                <span>{stat.label}</span>
                <span className={`stat-icon ${stat.color}`}>
                  <stat.icon size={19} />
                </span>
              </div>
              <strong>{stat.value}</strong>
              <p>
                {stat.detail}
                <ArrowRight size={13} />
              </p>
            </a>
          ))}
      </div>
      <div className="dashboard-main">
        {activity && <MonitorActivityPanels data={activity} />}
        {delivery && (
          <Section
            title="最近部署"
            subtitle="依据最近发布与健康检查"
            action={<CardLink href="/deployments">全部部署</CardLink>}
          >
            {data.recentDeployments.length ? (
              <DeploymentTable rows={data.recentDeployments} />
            ) : (
              <p className="mini-empty">暂无部署记录</p>
            )}
          </Section>
        )}
        <Section
          className={delivery ? undefined : 'dashboard-wide'}
          title="失败任务"
          subtitle="失败、超时及待检查的执行"
        >
          {data.recentFailedTasks.length ? (
            <TaskTable tasks={data.recentFailedTasks} compact />
          ) : (
            <p className="mini-empty">暂无失败任务</p>
          )}
        </Section>
        <Section
          className="dashboard-wide"
          title="最近任务"
          subtitle={`累计 ${data.totalTasks} 项 · ${data.activeTasks} 项待执行或处理中`}
          action={<CardLink href="/tasks">全部任务</CardLink>}
        >
          {data.recentTasks.length ? (
            <TaskTable tasks={data.recentTasks} />
          ) : (
            <p className="mini-empty">暂无任务记录</p>
          )}
        </Section>
        {((servers && !data.servers.total) || (projects && !data.projects)) && (
          <Section className="dashboard-wide" title="快速开始">
            <div className="dashboard-onboarding">
              {servers && !data.servers.total && <CardLink href="/servers">接入服务器</CardLink>}
              {projects && !data.projects && <CardLink href="/projects">新建项目</CardLink>}
            </div>
          </Section>
        )}
      </div>
    </>
  );
}

export function DashboardPage() {
  const { data, error, loading, reload } = useResource<Dashboard>('/dashboard', 10000);
  const delivery = useModule('delivery'),
    monitor = useModule('monitor');
  const activity = useResource<MonitorActivity>(
    monitor ? '/service-monitor-activity?limit=6' : null,
    10000,
  );
  return (
    <>
      <PageHeader
        title="平台概览"
        description=""
        action={
          <RefreshButton
            onClick={() => {
              refreshResourceLists('/service-portal');
              void Promise.all([reload(), activity.reload()]);
            }}
          />
        }
      />
      {delivery && <ServicePortal />}
      <ErrorBanner error={error} retry={reload} />
      <ErrorBanner error={activity.error} retry={activity.reload} />
      {loading && <Loading />}
      {data && <DashboardSummary data={data} activity={monitor ? activity.data : undefined} />}
    </>
  );
}
