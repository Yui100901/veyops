import { batchHref } from '../execution-graph/run/ReleaseBatch';
import { Fragment, useState } from 'react';
import { ChevronDown, ChevronUp, Radio, Terminal, Workflow } from 'lucide-react';
import { formatTime } from '../../api';
import { Status } from '../../components';
import type { Task } from '../../models';
import { executionFlowTaskPath } from '../execution-graph/graph-workbench-context';

import './task-center.css';

const taskTypeNames: Record<string, string> = {
  DOCKER_FLEET: 'Docker 批量作业',
  APP_TRANSFER: '应用迁移',
  COMMAND: '命令任务',
  NODE_ACTION: '节点动作',
  CONFIG_FILE: '配置文件',
  OPERATION_PLAN: '运维方案',
  PIPELINE: '构建与部署',
  GRAPH_CHECKOUT: '执行图源码拉取',
  EXECUTION_FLOW: '执行流',
  IMAGE_REBUILD: '历史镜像重建',
  IMAGE_OPERATION: '镜像操作',
  SERVICE_PROTECTION: '服务数据保护',
};

export function taskTypeLabel(task: Task) {
  if (task.type === 'COMMAND' && task.interactive) return '交互命令';
  if (task.executionMode === 'DEPLOY_ARTIFACT') return '产物部署';
  if (task.type !== 'PIPELINE') return taskTypeNames[task.type] ?? task.type;
  if (task.deliveryStage === 'BUILD' && task.deployAfterBuild) return '构建阶段';
  if (task.executionMode === 'BUILD_ONLY') return '构建';
  return '构建并部署';
}

export function TaskTable({ tasks, compact = false }: { tasks: Task[]; compact?: boolean }) {
  const [expanded, setExpanded] = useState<string | null>(null);
  return (
    <div className="table-scroll task-summary">
      <table className={'task-summary-table' + (compact ? ' dashboard-task-compact' : '')}>
        <thead>
          <tr>
            <th scope="col">任务名称</th>
            {!compact && (
              <th scope="col" className="task-type-col">
                类型
              </th>
            )}
            <th scope="col" className="task-status-col">
              状态
            </th>
            {!compact && (
              <th scope="col" className="task-time-col">
                创建时间
              </th>
            )}
            <th scope="col" className="task-toggle-col" aria-label="详情" />
          </tr>
        </thead>
        <tbody>
          {tasks.map((task) => {
            const type = taskTypeLabel(task);
            const key = task.type + ':' + task.id;
            const executionFlow = task.type === 'EXECUTION_FLOW';
            const href =
              executionFlow && task.projectId
                ? '#' + executionFlowTaskPath(task.projectId, task.flowRunId ?? task.id)
                : '#/tasks/' + task.id;
            const Icon = executionFlow ? Workflow : task.type === 'NODE_ACTION' ? Radio : Terminal;
            const open = expanded === key;
            const Chevron = open ? ChevronUp : ChevronDown;
            const image = task.imageOperation;
            return (
              <Fragment key={key}>
                <tr>
                  <td>
                    <a href={href} className="table-name" title={task.name}>
                      {!compact && (
                        <span className="tiny-icon">
                          <Icon size={15} aria-hidden="true" />
                        </span>
                      )}
                      <span className="task-title-text">{task.name}</span>
                    </a>
                    {task.batchId && task.projectId && (
                      <a className="text-link" href={batchHref(task.projectId, task.batchId)}>
                        发布批次
                      </a>
                    )}
                  </td>
                  {!compact && <td className="task-type-col">{type}</td>}
                  <td>
                    {task.approvalStatus === 'PENDING' ? (
                      <span className="tag">待审批</span>
                    ) : (
                      <Status value={task.status} />
                    )}
                  </td>
                  {!compact && <td className="task-time-col">{formatTime(task.createdAt)}</td>}
                  <td className="task-toggle-col">
                    <button
                      type="button"
                      className="button secondary small"
                      aria-expanded={open}
                      aria-label={(open ? '收起' : '展开') + '任务详情 ' + task.name}
                      onClick={() => setExpanded(open ? null : key)}
                    >
                      <Chevron size={16} aria-hidden="true" />
                    </button>
                  </td>
                </tr>
                {open && (
                  <tr className="task-expanded">
                    <td colSpan={compact ? 3 : 5}>
                      <dl>
                        <dt>任务名称</dt>
                        <dd>{task.name}</dd>
                        <dt>类型</dt>
                        <dd>{type}</dd>
                        <dt>创建时间</dt>
                        <dd>{formatTime(task.createdAt)}</dd>
                        {task.projectName && (
                          <>
                            <dt>项目</dt>
                            <dd>{task.projectName}</dd>
                          </>
                        )}
                        {task.nodeAction && (
                          <>
                            <dt>节点动作</dt>
                            <dd>
                              {task.nodeAction.name} · v{task.nodeAction.capability.version}
                            </dd>
                            <dt>原始来源</dt>
                            <dd>{task.nodeAction.source.name}</dd>
                            {task.sourceTaskId && (
                              <>
                                <dt>重试来源</dt>
                                <dd>
                                  <a className="text-link" href={'#/tasks/' + task.sourceTaskId}>
                                    查看来源任务
                                  </a>
                                </dd>
                              </>
                            )}
                          </>
                        )}
                        {image && (
                          <>
                            <dt>完整镜像引用</dt>
                            <dd>
                              <code>{image.reference}</code>
                            </dd>
                          </>
                        )}
                        {image?.imageId && (
                          <>
                            <dt>镜像 ID</dt>
                            <dd>
                              <code>{image.imageId}</code>
                            </dd>
                          </>
                        )}
                        {image?.sourceServerName && (
                          <>
                            <dt>来源服务器</dt>
                            <dd>{image.sourceServerName}</dd>
                          </>
                        )}
                      </dl>
                      <a className="text-link" href={href}>
                        打开任务记录
                      </a>
                    </td>
                  </tr>
                )}
              </Fragment>
            );
          })}
        </tbody>
      </table>
    </div>
  );
}
