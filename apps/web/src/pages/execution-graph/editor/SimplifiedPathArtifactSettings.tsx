import { Plus, Trash2 } from 'lucide-react';
import { useState } from 'react';
import type { ProjectDetail } from '../../../models';
import { ArtifactDefinitionPicker } from '../../projects/delivery/ArtifactDefinitionPicker';

export function SimplifiedPathArtifactSettings({
  project,
  ids,
  workspaceId,
  canEdit,
  change,
}: {
  project: ProjectDetail;
  ids: string[];
  workspaceId?: string;
  canEdit: boolean;
  change: (ids: string[]) => void;
}) {
  const [adding, setAdding] = useState(false);
  const choices = workspaceId ? [...ids, workspaceId] : ids;
  return (
    <div className="graph-fields" data-graph-node-field="finish.pathArtifactDefinitionIds">
      <strong>文件和目录产物</strong>
      {ids.map((id, index) => (
        <div key={id} className="graph-field-card graph-fields">
          <ArtifactDefinitionPicker
            project={project}
            label="登记产物"
            fieldId={`finish.pathArtifactDefinitionIds.${index}`}
            kinds={['FILE', 'DIRECTORY']}
            value={id}
            excludedIds={choices.filter((choice) => choice !== id)}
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
              excludedIds={choices}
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
