import { useRef, useState, type FormEvent } from 'react';
import { message, post, useResource } from '../../../api';
import { ErrorBanner, Field, Loading, Modal } from '../../../components';
import type { ProjectDetail } from '../../../models';
import { ArtifactDefinitionPicker } from '../../projects/delivery/ArtifactDefinitionPicker';
import type {
  GraphArtifactType,
  GraphCanvas,
  GraphCatalog,
  GraphFlowExpansion,
  GraphFlowTemplate,
} from '../execution-graph-definition';
import { simplifiedModel } from '../simplified-flow';
import type { TriggerConfig } from './graph-trigger-model';
import { CustomGraphTemplates } from './CustomGraphTemplates';
import { BuiltinFlowTemplate } from './BuiltinFlowTemplate';
import { JobInventory } from './JobInventory';
import './flow-templates.css';

const artifactNames: Record<GraphArtifactType, string> = {
  FILE: '文件',
  DIRECTORY: '目录产物',
  DOCKER_IMAGE: 'Docker 镜像',
};

type Seed = GraphFlowExpansion & { triggers?: TriggerConfig[] };

interface TemplateProps {
  quick?: boolean;
  serviceId?: string;
  reloadDraft?: () => Promise<boolean>;
  path: string;
  project: ProjectDetail;
  canvas: GraphCanvas;
  revision: number;
  dirty: boolean;
  isAdmin: boolean;
  insert: (expansion: GraphFlowExpansion) => void;
  applied: (startId?: string) => void;
  close: () => void;
}

export function ExecutionGraphTemplateDialog(props: TemplateProps) {
  const { path, project, canvas, revision, dirty, close, applied } = props;
  const catalog = useResource<GraphCatalog>(path + '/catalog');
  const scenarios = useResource<GraphFlowTemplate[]>(path + '/draft/templates/catalog');
  const templates = [...(scenarios.data ?? []), ...(catalog.data?.flowTemplates ?? [])];
  const [picked, setPicked] = useState<GraphFlowTemplate>();
  const [quickId, setQuickId] = useState(props.quick ? 'BUILD_DEPLOY' : '');
  const options = [
    ['BUILD_DEPLOY', '同机构建和部署'],
    ['BUILD_DISTRIBUTE', '跨机构建和部署'],
    ['FROM_UPSTREAM', '接收已有上游'],
    ['HISTORY_DEPLOY', '仅部署或回滚'],
    ['BUILD_ONLY', '仅构建'],
    ['SPLIT_DEPLOY', '一次构建，分路部署'],
    ['PARALLEL_DEPLOY', '并行构建'],
  ].filter(([id]) => scenarios.data?.some((s) => s.id === id));
  const template = quickId ? scenarios.data?.find((t) => t.id === quickId) : picked;
  function setTemplate(choice?: GraphFlowTemplate) {
    setQuickId('');
    setPicked(choice);
  }
  const serviceId = quickId
    ? (props.serviceId ?? (project.services.length === 1 ? project.services[0].id : undefined))
    : undefined;
  const repos = useResource<{ repositoryId: string; repoPath: string; isPrimary: boolean }[]>(
    serviceId ? '/services/' + serviceId + '/repositories' : null,
  );
  const primary =
    repos.data?.find((r) => r.isPrimary) ?? (repos.data?.length === 1 ? repos.data[0] : undefined);
  const quick = quickId ? { serviceId, primary } : undefined;

  const delivery = project.workspace?.delivery !== false;
  const [custom, setCustom] = useState(!delivery);
  const [inventory, setInventory] = useState(false);
  const [seed, setSeed] = useState<Seed>();
  const [busy, setBusy] = useState(false);
  function copy(expansion: Seed) {
    setSeed(expansion);
    setCustom(true);
    setTemplate(undefined);
  }
  const actions = { busy, setBusy, copy, back: () => setTemplate(undefined) };
  return (
    <Modal
      wide
      title={quickId && !custom ? '快速创建部署草稿' : '添加执行流'}
      description="选择模板，核对入口和产物流向后追加。新规则保持暂停，不会发布或运行。"
      busy={busy}
      onClose={close}
    >
      <div className="row-actions flow-template-tabs">
        {delivery && (
          <button
            type="button"
            className={'button ' + (!custom && !inventory ? 'primary' : 'secondary')}
            disabled={busy}
            aria-pressed={!custom && !inventory}
            onClick={() => {
              if (quickId || inventory) setTemplate();
              setInventory(false);
              setCustom(false);
              setSeed(undefined);
            }}
          >
            {quickId ? '全部内置模板' : '系统内置'}
          </button>
        )}
        <button
          type="button"
          className={'button ' + (custom ? 'primary' : 'secondary')}
          disabled={busy}
          aria-pressed={custom}
          onClick={() => {
            setInventory(false);
            setCustom(true);
          }}
        >
          自定义
        </button>
        {delivery && (
          <button
            type="button"
            disabled={busy}
            aria-pressed={inventory}
            className={'button ' + (inventory ? 'primary' : 'secondary')}
            onClick={() => {
              setTemplate();
              setCustom(false);
              setSeed(undefined);
              setInventory(true);
            }}
          >
            作业迁移
          </button>
        )}
      </div>
      <JobInventory
        active={inventory}
        templates={scenarios.data ?? []}
        isAdmin={props.isAdmin}
        choose={(choice) => {
          setInventory(false);
          setTemplate(choice);
        }}
      />
      {quickId && !custom && options.length > 0 && (
        <div className="form-body">
          <Field label="项目部署方式">
            <select disabled={busy} value={quickId} onChange={(e) => setQuickId(e.target.value)}>
              {options.map(([id, name]) => (
                <option key={id} value={id}>
                  {name}
                </option>
              ))}
            </select>
          </Field>
          <p className="field-note">
            复用系统内置模板，切换方式会重置本次填写。确认后可继续编辑节点、条件和并行分支。
          </p>
        </div>
      )}
      {quickId &&
        !custom &&
        canvas.nodes.some(
          (n) => n.type === 'START' && n.start?.sources?.some((s) => !s.repositoryId),
        ) && (
          <p role="status" className="field-note">
            原草稿有未选仓库的入口。追加时将保留它们，请先补齐或在画布上移除不用的示例，再检查整图发布条件。
          </p>
        )}
      {inventory ? null : custom ? (
        <CustomGraphTemplates
          path={path}
          project={project}
          canvas={canvas}
          revision={revision}
          dirty={dirty}
          close={close}
          applied={applied}
          seed={seed}
          setBusy={setBusy}
        />
      ) : template ? (
        template.id === 'MINIMAL_CI_CD' || template.id === 'COMPLETE_CI_CD' ? (
          <LegacyFlowTemplate {...props} {...actions} template={template} />
        ) : quick && repos.loading ? (
          <Loading />
        ) : (
          <BuiltinFlowTemplate
            key={template.id}
            {...props}
            {...actions}
            quick={quick}
            template={template}
          />
        )
      ) : (
        <div className="form-body">
          <ErrorBanner error={catalog.error} retry={catalog.reload} />
          <ErrorBanner error={scenarios.error} retry={scenarios.reload} />
          {(catalog.loading || scenarios.loading) && <Loading />}
          <div className="flow-template-grid">
            {templates.map((choice) => (
              <button
                type="button"
                key={choice.id}
                className="graph-field-card flow-template-card"
                onClick={() => setTemplate(choice)}
              >
                <strong>{choice.name}</strong>
                <span>
                  {choice.id === 'SPLIT_DEPLOY' ? '3 至 7' : choice.entries?.length} 个入口
                </span>
                <small>{choice.description}</small>
              </button>
            ))}
          </div>
          {!catalog.loading && !scenarios.loading && !templates.length && (
            <p className="field-note">暂无可用的流程模板。</p>
          )}
        </div>
      )}
    </Modal>
  );
}

function LegacyFlowTemplate({
  path,
  project,
  template,
  insert,
  close,
  busy,
  setBusy,
  back,
  copy,
}: TemplateProps & {
  template: GraphFlowTemplate;
  busy: boolean;
  setBusy: (busy: boolean) => void;
  back: () => void;
  copy: (seed: Seed) => void;
}) {
  const [artifact, setArtifact] = useState<GraphArtifactType>('DIRECTORY');
  const [artifactDefinitionId, setArtifactDefinitionId] = useState<string>();
  const [error, setError] = useState('');
  const pending = useRef(false);
  async function expand(duplicate = false) {
    if (pending.current) return;
    pending.current = true;
    setBusy(true);
    setError('');
    try {
      const expansion = await post<GraphFlowExpansion>(path + '/draft/templates/expand', {
        templateId: template.id,
        artifactType: artifact,
        artifactDefinitionId,
        model: simplifiedModel,
      });
      if (duplicate) copy(expansion);
      else {
        insert(expansion);
        close();
      }
    } catch (err) {
      setError(message(err));
    } finally {
      pending.current = false;
      setBusy(false);
    }
  }
  return (
    <form
      onSubmit={(event: FormEvent) => {
        event.preventDefault();
        void expand();
      }}
      aria-busy={busy}
    >
      <div className="form-body">
        <h3>{template.name}</h3>
        {template.entries?.map((entry) => (
          <p className="field-note" key={entry.name}>
            {entry.steps.join(' → ')}
          </p>
        ))}
        <Field label="交付类型">
          <select
            disabled={busy}
            value={artifact}
            onChange={(event) => {
              setArtifactDefinitionId(undefined);
              setArtifact(event.target.value as GraphArtifactType);
            }}
          >
            {template.artifactTypes.map((type) => (
              <option key={type} value={type}>
                {artifactNames[type]}
              </option>
            ))}
          </select>
        </Field>
        <ArtifactDefinitionPicker
          key={artifact}
          project={project}
          label="交付产物"
          kinds={[artifact]}
          value={artifactDefinitionId}
          placeholder="稍后在执行链中设置"
          canCreate
          disabled={busy}
          onChange={(definition) => setArtifactDefinitionId(definition?.id)}
        />
        <ErrorBanner error={error} />
      </div>
      <div className="modal-footer">
        <button type="button" className="button secondary" disabled={busy} onClick={back}>
          返回选择
        </button>
        <button
          type="button"
          className="button secondary"
          disabled={busy}
          onClick={() => void expand(true)}
        >
          复制为自定义模板
        </button>
        <button type="submit" className="button primary" disabled={busy}>
          {busy ? '正在展开…' : '添加到草稿'}
        </button>
      </div>
    </form>
  );
}
