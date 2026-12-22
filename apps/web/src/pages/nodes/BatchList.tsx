import type { NodeBatch } from '../../models';
import { formatTime } from '../../api';

const states = {
  PENDING: '等待放行',
  RUNNING: '执行中',
  PASSED: '已通过',
  STOPPED: '已停止',
  PAUSED: '待核实，已暂停',
  CANCELLED: '未放行',
};

export function BatchList({ rows }: { rows?: NodeBatch[] }) {
  if (!rows?.length) return null;
  return (
    <section aria-label="批次放行" className="node-batches">
      <h4>批次放行</h4>
      <p className="node-dim">按每批计划数计算。结果未明时停止后续派发，核实后不会自动续发。</p>
      <ol>
        {rows.map((b) => (
          <li key={b.number}>
            <div className="node-line">
              <strong>
                {b.canary ? '首台验证' : '批次 ' + b.number} · 第 {b.first}
                {b.size > 1 ? '–' + (b.first + b.size - 1) : ''} 项
              </strong>
              <span>
                {b.canary
                  ? '必须明确成功'
                  : '至少成功 ' +
                    Math.ceil((b.size * b.successPercent) / 100) +
                    ' 台（' +
                    b.successPercent +
                    '%）'}
              </span>
            </div>
            {b.status && (
              <>
                <div className="node-line">
                  <span>
                    {states[b.status]} · 成功 {b.successful}/{b.size}，失败 {b.failed}，待核实{' '}
                    {b.uncertain}，取消 {b.cancelled}
                  </span>
                  <small>
                    {b.decidedAt
                      ? '决定于 ' + formatTime(b.decidedAt)
                      : b.startedAt
                        ? '开始于 ' + formatTime(b.startedAt)
                        : ''}
                  </small>
                </div>
                {b.reason && <span className="node-blocked">{b.reason}</span>}
              </>
            )}
          </li>
        ))}
      </ol>
    </section>
  );
}
