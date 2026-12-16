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
import './flow-templates.css';

const artifactNames: Record<GraphArtifactType, string> = {
  FILE: '文件',
  DIRECTORY: '目录产物',
  DOCKER_IMAGE: 'Docker 镜像',
};

type Seed = GraphFlowExpansion & { triggers?: TriggerConfig[] };

interface TemplateProps {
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
  const [template, setTemplate] = useState<GraphFlowTemplate>();
  const [custom, setCustom] = useState(false);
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
      title="添加执行流"
      description="选择模板，核对入口和产物流向后追加。新规则保持暂停，不会发布或运行。"
      busy={busy}
      onClose={close}
    >
      <div className="row-actions flow-template-tabs">
        <button
          type="button"
          className={'button ' + (!custom ? 'primary' : 'secondary')}
          disabled={busy}
          aria-pressed={!custom}
          onClick={() => {
            setCustom(false);
            setSeed(undefined);
          }}
        >
          系统内置
        </button>
        <button
          type="button"
          className={'button ' + (custom ? 'primary' : 'secondary')}
          disabled={busy}
          aria-pressed={custom}
          onClick={() => setCustom(true)}
        >
          自定义
        </button>
      </div>
      {custom ? (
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
        ) : (
          <BuiltinFlowTemplate {...props} {...actions} template={template} />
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
