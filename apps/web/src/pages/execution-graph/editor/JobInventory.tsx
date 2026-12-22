import { useState } from 'react';
import { Field } from '../../../components';
import type { GraphFlowTemplate } from '../execution-graph-definition';
import {
  blankInventory,
  distributionJob,
  inventoryChoices,
  inventoryError,
  inventoryFields,
  mapInventory,
  simpleJob,
  type Inventory,
} from './job-inventory';

export function JobInventory({
  active,
  templates,
  choose,
  isAdmin,
}: {
  active: boolean;
  templates: GraphFlowTemplate[];
  choose: (t: GraphFlowTemplate) => void;
  isAdmin: boolean;
}) {
  const [value, setValue] = useState(blankInventory);
  const [show, setShow] = useState(false);
  function reset(v: Inventory) {
    setValue(v);
    setShow(false);
  }
  if (!active) return null;
  const { id, rows } = mapInventory(value);
  const issue = inventoryError(value);
  const selected = templates.find((t) => t.id === id);
  const blocked = rows.filter((row) => row.status === '暂不支持');
  const admin = ['BUILD_DISTRIBUTE', 'SPLIT_DEPLOY', 'FROM_UPSTREAM'].includes(id);
  return (
    <section aria-label="作业迁移清单" className="form-body flow-template-body inventory">
      <div className="graph-fields">
        <h3>旧作业依赖盘点</h3>
        <p className="field-note">
          每次核对一个作业。只填脱敏代号和依赖名称，禁止粘贴脚本、配置文件、密钥和真实地址。清单仅保留在当前页面，关闭弹窗后清除。
        </p>
        <div className="row-actions">
          <button type="button" className="button secondary small" onClick={() => reset(simpleJob)}>
            示例 · 简单构建
          </button>
          <button
            type="button"
            className="button secondary small"
            onClick={() => reset(distributionJob)}
          >
            示例 · 参数与跨机交付
          </button>
          <button
            type="button"
            className="button secondary small"
            onClick={() => reset(blankInventory)}
          >
            清空清单
          </button>
        </div>
        {!show || issue ? (
          <>
            <div className="inventory-fields">
              {inventoryFields.map(([key, label, example]) => (
                <Field key={key} label={label}>
                  <input
                    autoComplete="off"
                    spellCheck={false}
                    value={value[key]}
                    maxLength={160}
                    placeholder={example}
                    onChange={(e) => reset({ ...value, [key]: e.target.value })}
                  />
                </Field>
              ))}
              {(Object.keys(inventoryChoices) as (keyof typeof inventoryChoices)[]).map((key) => {
                const [label, options] = inventoryChoices[key];
                return (
                  <Field key={key} label={label}>
                    <select
                      value={value[key]}
                      onChange={(e) => reset({ ...value, [key]: e.target.value })}
                    >
                      {options.map((option) => (
                        <option key={option}>{option}</option>
                      ))}
                    </select>
                  </Field>
                );
              })}
            </div>
            {show && issue && (
              <p role="alert" className="field-note">
                {issue}
              </p>
            )}
            <div className="row-actions">
              <button type="button" className="button primary" onClick={() => setShow(true)}>
                预览迁移映射
              </button>
              <small>不读取旧系统，不写入项目。</small>
            </div>
          </>
        ) : (
          <>
            <h4>
              {value.job} · {selected?.name ?? '建议模板'} <code>{id}</code>
            </h4>
            <p className="field-note">
              按以下差异手动配置。只会打开系统内置模板，清单内容不会传入模板或发送到服务端。生成草稿后仍可修改节点和连线。
            </p>
            {blocked.length > 0 && (
              <p role="alert">
                有 {blocked.length} 项暂不支持。请先保留原作业，解决差异后再评估切换。
              </p>
            )}
            <dl className="inventory-review">
              {rows.map((row) => (
                <div key={row.name}>
                  <dt>
                    {row.name} <span data-blocked={row.status === '暂不支持'}>{row.status}</span>
                  </dt>
                  <dd>{row.detail}</dd>
                </div>
              ))}
            </dl>
            {admin && !isAdmin && (
              <p role="status">此模板含上游规则，追加草稿需要管理员。请勿临时扩大目标授权。</p>
            )}
            <p className="field-note">
              填写并预览模板后，需再次确认才会追加可编辑草稿。不会发布、启用 Hook
              或运行。生产写入仍由旧作业独占。
            </p>
            <div className="row-actions">
              <button type="button" className="button secondary" onClick={() => setShow(false)}>
                修改清单
              </button>
              <button
                type="button"
                disabled={!selected || (admin && !isAdmin)}
                className="button primary"
                onClick={() => selected && choose(selected)}
              >
                打开内置模板配置
              </button>
            </div>
          </>
        )}
      </div>
    </section>
  );
}
