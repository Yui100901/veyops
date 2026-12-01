import { Plus, Trash2 } from 'lucide-react';
import { useState } from 'react';
import type { ProjectDetail } from '../../../models';
import { ArtifactDefinitionPicker } from '../../projects/delivery/ArtifactDefinitionPicker';

export function SimplifiedPathArtifactSettings({
  project,
  ids,
  canEdit,
  change,
}: {
  project: ProjectDetail;
  ids: string[];
  canEdit: boolean;
  change: (ids: string[]) => void;
}) {
  const [adding, setAdding] = useState(false);
  return (
    <div className="graph-fields" data-graph-node-field="finish.pathArtifactDefinitionIds">
      <strong>登记文件和目录产物</strong>
      <p className="field-note">
        选择要归档的文件或目录。目录路径 <code>.</code> 会归档整个工作区，包括隐藏文件、Git
        元数据和环境配置。
      </p>
      {ids.map((id, index) => (
        <div key={id} className="graph-field-card graph-fields">
          <ArtifactDefinitionPicker
            project={project}
            label="登记产物"
            fieldId={`finish.pathArtifactDefinitionIds.${index}`}
            kinds={['FILE', 'DIRECTORY']}
            value={id}
            excludedIds={ids.filter((choice) => choice !== id)}
            disabled={!canEdit}
            onChange={(value) =>
              change(ids.flatMap((other) => (other === id ? (value ? [value.id] : []) : [other])))
            }
          />
          {canEdit && (
            <div className="workbench-actions">
              <button
                type="button"
                className="button secondary small"
                onClick={() => change(ids.filter((other) => other !== id))}
              >
                <Trash2 size={15} aria-hidden="true" /> 移除登记
              </button>
            </div>
          )}
        </div>
      ))}
      {canEdit &&
        ids.length < 20 &&
        (adding ? (
          <div className="graph-field-card graph-fields">
            <ArtifactDefinitionPicker
              project={project}
              label="选择文件或目录产物"
              kinds={['FILE', 'DIRECTORY']}
              excludedIds={ids}
              canCreate
              onChange={(value) => {
                if (!value) return;
                change([...ids, value.id]);
                setAdding(false);
              }}
            />
            <div className="workbench-actions">
              <button
                type="button"
                className="button secondary small"
                onClick={() => setAdding(false)}
              >
                取消添加
              </button>
            </div>
          </div>
        ) : (
          <div className="workbench-actions">
            <button
              type="button"
              className="button secondary small"
              onClick={() => setAdding(true)}
            >
              <Plus size={15} aria-hidden="true" /> 添加文件或目录产物
            </button>
          </div>
        ))}
    </div>
  );
}
